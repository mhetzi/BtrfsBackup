package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/sysd"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/gofrs/flock"
	"golang.org/x/sys/unix"
)

type BtrfsReceive struct {
	receiveingSnapshot string

	cmd    *exec.Cmd
	cancel context.CancelFunc
	ctx    context.Context

	err io.ReadCloser
	out io.ReadCloser

	streamPipeWrite io.WriteCloser
	targetPath      string
}

func NewBtrfsReceive(metadata *btrfs.ToReceiverMetadata, target config.TargetConfig) (*BtrfsReceive, error) {
	stderr := stdio.GetStderr()
	if metadata == nil || metadata.Snapshot == nil || *metadata.Snapshot == "" {
		return nil, fmt.Errorf("receive metadata does not contain a snapshot name")
	}
	if metadata.Parent != nil && *metadata.Parent != "" {
		parentPath, err := receivedSnapshotPath(target.Path, *metadata.Parent)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(parentPath); err != nil {
			if os.IsNotExist(err) {
				if stderr != nil {
					fmt.Fprintf(stderr, "%v: %q\n", btrfs.ErrReceiveParentMissing, *metadata.Parent)
				}
				return nil, btrfs.ErrReceiveParentMissing
			}
			if stderr != nil {
				fmt.Fprintf(stderr, "check receive parent %q: %v\n", parentPath, err)
			}
			return nil, fmt.Errorf("check receive parent %q: %v", parentPath, err)
		}
	}

	snapshotPath, err := receivedSnapshotPath(target.Path, *metadata.Snapshot)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(snapshotPath); err == nil {
		return nil, fmt.Errorf("%w: %q", btrfs.ErrReceiveSnapshotExists, *metadata.Snapshot)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("check receive snapshot %q: %w", snapshotPath, err)
	}
	fmt.Fprintf(stderr, "Receiving snapshot %q\n", *metadata.Snapshot)
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, "btrfs", "receive", target.Path)
	fmt.Fprintf(stderr, "RECEIVER: cmd args: %v\n", command.Args)

	out, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}

	e, err := command.StderrPipe()
	if err != nil {
		return nil, err
	}

	readStream, writeStream, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("create btrfs receive pipe: %w", err)
	}
	command.Stdin = readStream

	err = command.Start()
	if err != nil {
		_ = readStream.Close()
		_ = writeStream.Close()
		cancel()
		return nil, err
	}
	if err := readStream.Close(); err != nil {
		cancel()
		_ = writeStream.Close()
		_ = command.Wait()
		return nil, fmt.Errorf("close parent receive pipe reader: %w", err)
	}

	output := stderr
	if output == nil {
		output = io.Discard
	}
	go io.Copy(io.Discard, out)
	go io.Copy(output, e)

	return &BtrfsReceive{
		cmd:                command,
		cancel:             cancel,
		ctx:                ctx,
		out:                out,
		err:                e,
		streamPipeWrite:    writeStream,
		targetPath:         target.Path,
		receiveingSnapshot: *metadata.Snapshot,
	}, nil

}

func (receiver *BtrfsReceive) Finish(hostSpawn bool) error {
	closeErr := receiver.streamPipeWrite.Close()
	waitErr := receiver.cmd.Wait()
	receiver.cancel()
	if closeErr != nil {
		waitErr = errors.Join(waitErr, fmt.Errorf("close receive stream: %w", closeErr))
	}
	if waitErr != nil {
		receiveErr := fmt.Errorf("btrfs receive: %w", waitErr)
		return errors.Join(receiveErr, receiver.cleanupPartial(hostSpawn))
	}
	return nil
}

func (receiver *BtrfsReceive) Abort(hostSpawn bool) error {
	receiver.cancel()
	_ = receiver.streamPipeWrite.Close()
	_ = receiver.cmd.Wait()
	return receiver.cleanupPartial(hostSpawn)
}

func (receiver *BtrfsReceive) cleanupPartial(hostSpawn bool) error {
	snapshotPath, err := receivedSnapshotPath(receiver.targetPath, receiver.receiveingSnapshot)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(snapshotPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("inspect incomplete received snapshot %q: %w", snapshotPath, err)
	}
	if err := deleteSubvolume(snapshotPath, hostSpawn); err != nil {
		return fmt.Errorf("remove incomplete received snapshot: %w", err)
	}
	return nil
}

func logReceiveError(err error) {
	stderr := stdio.GetStderr()
	if err == nil {
		return
	}
	message := err.Error()
	if logErr := exec.Command("logger", "-t", btrfs.ReceiveLogTag, "--", message).Run(); logErr != nil {
		fmt.Fprintf(stderr, "log receive error: %v: %v\n", logErr, message)
	}
	errfile, err := os.OpenFile("/tmp/btrfsBackup.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		fmt.Fprintf(stderr, "open receive error log: %v (original error: %s)\n", err, message)
		return
	}
	defer errfile.Close()
	if _, err := fmt.Fprintf(errfile, "log receive error: %s\n", message); err != nil {
		fmt.Fprintf(stderr, "write receive error log: %v\n", err)
	}
}

func runReceiveMode(options CLIOptions, c *config.Config) error {
	stderr := stdio.GetStderr()

	if c != nil {
		units, err := sysd.NewSystemdUnits(c.SystemdUnits)
		if err != nil {
			fmt.Fprintf(stderr, "load systemd units: %v\n", err)
		}
		units.StartingBackup()
		defer units.FinishedBackup()
	}
	err := receive(options.HostSpawn, options.RestrictPath, nil, c)
	/* Maybe it reaches the sender, if it is alive and there was some other error */
	if err == nil {
		fmt.Fprintln(stderr, "Receive completed successfully")
		return nil
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		logReceiveError(err)
	}
	return err
}

func validateReceiveTarget(target *config.TargetConfig) error {
	if target.Path == "" || target.Path == "." || target.Path == ".." || !filepath.IsAbs(target.Path) {
		return fmt.Errorf("receive target %q must have an absolute path", target.Name)
	}
	return nil
}

func printReceiveProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	printProgress(sent, total, elapsed, buff_unread, buff_size, "Receive progress")
}

func writeResponseEnvelope(output io.Writer, metadata btrfs.FromReceiverMetadata) error {
	data, err := json.Marshal(metadata)
	if slices.Index(data, 0) == 0 {
		data = data[1:]
	}
	idx := slices.Index(data, 0)
	if idx != -1 {
		data = data[:idx]
	} else {
		idx = len(data)
	}
	if err != nil {
		return fmt.Errorf("encode receive metadata: %w", err)
	}
	if _, err := io.WriteString(output, btrfs.ResponseEnvelopeMagic); err != nil {
		return fmt.Errorf("write receive envelope magic: %w", err)
	}
	if err := binary.Write(output, binary.LittleEndian, uint32(idx)); err != nil {
		return fmt.Errorf("write receive metadata length: %w", err)
	}
	if sent_bytes, err := output.Write(data); err != nil {
		return fmt.Errorf("write receive metadata: %w (sent %d bytes, expected %d)", err, sent_bytes, len(data))
	}
	if flusher, ok := output.(interface{ Flush() error }); ok {
		if err := flusher.Flush(); err != nil {
			return fmt.Errorf("flush receive response: %w", err)
		}
	}
	return nil
}

func writeErr(meta btrfs.FromReceiverMetadata, stream io.Writer, err error, close bool) {
	stderr := stdio.GetStderr()
	meta.SetErr(err, close)
	if responseErr := writeResponseEnvelope(stream, meta); responseErr != nil {
		fmt.Fprintf(stderr, "write receive error response: %v\n", responseErr)
	}
}

func rejectReceiveProtocolVersion(output io.Writer, requestVersion uint32) error {
	rejection := fmt.Errorf(
		"unsupported receive protocol version %d (server protocol version %d)",
		requestVersion,
		btrfs.PROTO_VER,
	)
	response := btrfs.FromReceiverMetadata{Version: btrfs.PROTO_VER}
	response.SetErr(rejection, true)
	if err := writeResponseEnvelope(output, response); err != nil {
		return fmt.Errorf("%w; failed to send protocol rejection response: %v", rejection, err)
	}
	return rejection
}

func receive(hostSpawn bool, restrictPath string, target *config.TargetConfig, cfg *config.Config) error {
	stderr := os.Stderr
	stdout := os.Stdout

	errfile, logErr := os.OpenFile("/tmp/btrfsBackup.info.log", os.O_CREATE|os.O_RDWR|os.O_APPEND, 0644)
	if logErr != nil {
		fmt.Fprintf(stderr, "open receive log: %v\n", logErr)
	} else {
		defer errfile.Close()
		fmt.Fprintln(errfile, "Receive session started")
	}
	logf := func(format string, args ...any) {
		if errfile != nil {
			fmt.Fprintf(errfile, format, args...)
		}
	}

	stdio.RedirectStdoutStderr(errfile, stderr)

	stream := bufio.NewReader(os.Stdin)
	var receiver *BtrfsReceive
	var targetLock *flock.Flock
	var benchmarkExpected, benchmarkReceived uint64
	var binaryTransferReceived uint64
	benchmarkActive := false
	binaryTransferActive := false
	var expectedFrameSequence uint64
	defer func() {
		if receiver != nil {
			if err := receiver.Abort(hostSpawn); err != nil {
				fmt.Fprintf(stderr, "abort and clean incomplete receive: %v\n", err)
			}
		}
		if targetLock != nil {
			_ = targetLock.Unlock()
		}
	}()

	for {
		res := btrfs.FromReceiverMetadata{
			Version:        btrfs.PROTO_VER,
			ReceiveWritten: 0,
		}

		if binaryTransferActive {
			frame, err := btrfs.ReadTransferFrame(stream)
			if err != nil {
				if receiver != nil {
					if abortErr := receiver.Abort(hostSpawn); abortErr != nil {
						err = errors.Join(err, fmt.Errorf("abort incomplete receive: %w", abortErr))
					}
					receiver = nil
				}
				if targetLock != nil {
					_ = targetLock.Unlock()
					targetLock = nil
				}
				transferErr := fmt.Errorf("binary transfer ended without a valid end frame: %w", err)
				writeErr(res, stdout, transferErr, true)
				return transferErr
			}
			res.FrameSequence = frame.Sequence
			if frame.Sequence != expectedFrameSequence {
				transferErr := fmt.Errorf(
					"unexpected transfer frame sequence %d, expected %d",
					frame.Sequence,
					expectedFrameSequence,
				)
				if receiver != nil {
					if abortErr := receiver.Abort(hostSpawn); abortErr != nil {
						transferErr = errors.Join(transferErr, fmt.Errorf("abort incomplete receive: %w", abortErr))
					}
					receiver = nil
				}
				if targetLock != nil {
					_ = targetLock.Unlock()
					targetLock = nil
				}
				writeErr(res, stdout, transferErr, true)
				return transferErr
			}

			switch frame.Type {
			case btrfs.TransferFrameData:
				if benchmarkActive {
					if benchmarkReceived > benchmarkExpected ||
						uint64(len(frame.Payload)) > benchmarkExpected-benchmarkReceived {
						err = fmt.Errorf("benchmark data exceeds declared size %d", benchmarkExpected)
					} else {
						benchmarkReceived += uint64(len(frame.Payload))
						binaryTransferReceived += uint64(len(frame.Payload))
						res.ReceiveWritten = len(frame.Payload)
					}
				} else if receiver == nil {
					err = fmt.Errorf("received binary data without an active snapshot receive")
				} else if ^uint64(0)-binaryTransferReceived < uint64(len(frame.Payload)) {
					err = fmt.Errorf("binary transfer byte count overflow")
				} else {
					var written int
					written, err = receiver.streamPipeWrite.Write(frame.Payload)
					res.ReceiveWritten = written
					if err == nil && written != len(frame.Payload) {
						err = io.ErrShortWrite
					}
					if err == nil {
						binaryTransferReceived += uint64(written)
					}
				}
				if err != nil {
					if receiver != nil {
						if abortErr := receiver.Abort(hostSpawn); abortErr != nil {
							err = errors.Join(err, fmt.Errorf("abort incomplete receive: %w", abortErr))
						}
						receiver = nil
					}
					if targetLock != nil {
						_ = targetLock.Unlock()
						targetLock = nil
					}
					transferErr := fmt.Errorf("process binary data frame %d: %w", frame.Sequence, err)
					writeErr(res, stdout, transferErr, true)
					return transferErr
				}
				if expectedFrameSequence == ^uint64(0) {
					transferErr := fmt.Errorf("transfer frame sequence exhausted")
					if receiver != nil {
						if abortErr := receiver.Abort(hostSpawn); abortErr != nil {
							transferErr = errors.Join(transferErr, fmt.Errorf("abort incomplete receive: %w", abortErr))
						}
						receiver = nil
					}
					if targetLock != nil {
						_ = targetLock.Unlock()
						targetLock = nil
					}
					writeErr(res, stdout, transferErr, true)
					return transferErr
				}
				expectedFrameSequence++
			case btrfs.TransferFrameEnd:
				var finishErr error
				if benchmarkActive {
					if benchmarkReceived != benchmarkExpected {
						finishErr = fmt.Errorf(
							"benchmark received %d bytes, expected %d",
							benchmarkReceived,
							benchmarkExpected,
						)
					}
				} else if receiver == nil {
					finishErr = fmt.Errorf("received transfer end without an active snapshot receive")
				} else {
					finishErr = receiver.Finish(hostSpawn)
					receiver = nil
				}
				if targetLock != nil {
					_ = targetLock.Unlock()
					targetLock = nil
				}
				if finishErr != nil {
					res.SetErr(finishErr, true)
				} else {
					res.TransferDone = true
				}
				res.TransferBytes = binaryTransferReceived
				binaryTransferActive = false
				benchmarkActive = false
				if err := writeResponseEnvelope(stdout, res); err != nil {
					return fmt.Errorf("write transfer completion response: %w", err)
				}
				if finishErr != nil {
					return fmt.Errorf("finish binary transfer: %w", finishErr)
				}
				continue
			}

			if err := writeResponseEnvelope(stdout, res); err != nil {
				return fmt.Errorf("write transfer frame response: %w", err)
			}
			continue
		}

		metadata, err := getMetadata(stream)
		if err == io.EOF {
			if receiver != nil {
				abortErr := receiver.Abort(hostSpawn)
				receiver = nil
				if abortErr != nil {
					return errors.Join(fmt.Errorf("receive stream closed before explicit binary end frame"), fmt.Errorf("abort incomplete receive: %w", abortErr))
				}
				return fmt.Errorf("receive stream closed before explicit binary end frame")
			}
			return nil
		}
		if err != nil {
			return err
		}
		if metadata.Version != btrfs.PROTO_VER {
			return rejectReceiveProtocolVersion(stdout, metadata.Version)
		}

		if metadata.BenchmarkStart {
			if receiver != nil {
				err := fmt.Errorf("cannot start benchmark during an active receive")
				writeErr(res, stdout, err, true)
				return err
			}
			if metadata.SizeBytes == 0 || metadata.SizeBytes > config.MaxBenchmarkTransferSize {
				err := fmt.Errorf(
					"benchmark size must be between 1 and %s",
					btrfs.FormatBytes(config.MaxBenchmarkTransferSize),
				)
				writeErr(res, stdout, err, true)
				return err
			}
			benchmarkExpected = metadata.SizeBytes
			benchmarkReceived = 0
			binaryTransferReceived = 0
			benchmarkActive = true
			binaryTransferActive = true
			binaryTransferReceived = 0
			expectedFrameSequence = 1
			if err := writeResponseEnvelope(stdout, res); err != nil {
				return fmt.Errorf("write benchmark start response: %w", err)
			}
			continue
		}

		if target == nil && metadata.TargetPath != "" {
			target = &config.TargetConfig{Path: metadata.TargetPath}
		}
		if target != nil && metadata.TargetPath != "" {
			if err := validateReceiveTarget(target); err != nil {
				writeErr(res, stdout, err, true)
				return err
			}
			if err := validateRestrictedPath(target.Path, restrictPath); err != nil {
				writeErr(res, stdout, err, true)
				return err
			}
		}

		if metadata.ListSnapshots {
			if target == nil {
				err := fmt.Errorf("receive metadata does not contain a target path")
				writeErr(res, stdout, err, true)
				return err
			}
			res.SnapshotList, err = btrfs.LsSnapshots(target.Path)
			if err != nil {
				logf("lsSnapshots: %v\n", err)
				writeErr(res, stdout, err, true)
				return err
			}
		}

		if metadata.Snapshot != nil && *metadata.Snapshot != "" {
			if receiver != nil {
				logReceiveError(fmt.Errorf("new snapshot beginning found, canceling the old one"))
				if abortErr := receiver.Abort(hostSpawn); abortErr != nil {
					err = errors.Join(err, fmt.Errorf("abort incomplete receive: %w", abortErr))
				}
				receiver = nil
			}
			if targetLock != nil {
				_ = targetLock.Unlock()
				targetLock = nil
			}
			if target == nil {
				err_ := fmt.Errorf("receive metadata does not contain a target path")
				writeErr(res, stdout, err_, true)
				return err_
			}
			if err := validateReceiveTarget(target); err != nil {
				logf("validate receive target: %v\n", err)
				writeErr(res, stdout, err, true)
				return err
			}
			if err := validateRestrictedPath(target.Path, restrictPath); err != nil {
				logf("validate restricted path: %v\n", err)
				writeErr(res, stdout, err, true)
				return err
			}

			if cfg != nil && cfg.Receiver != nil && cfg.Receiver.ExclusiveTargets {
				lock, err := getFlock(cfg, target)
				if err != nil {
					logf("getFlock: %v\n", err)
					writeErr(res, stdout, err, true)
					return err
				}
				fmt.Fprintf(stderr, "Waiting for lock on %q...\n", lock.Path())
				if err := waitForReceiveLock(lock, stream, os.Stdin); err != nil {
					logf("wait for receive lock: %v\n", err)
					writeErr(res, stdout, err, true)
					return fmt.Errorf("wait for receive lock: %w", err)
				}
				targetLock = lock
			}
			receiver, err = NewBtrfsReceive(metadata, *target)
			if err != nil {
				if errors.Is(err, btrfs.ErrReceiveParentMissing) || errors.Is(err, btrfs.ErrReceiveSnapshotExists) {
					writeErr(res, stdout, err, false)
					continue
				}
				writeErr(res, stdout, err, true)
				return err
			}
			binaryTransferActive = true
			binaryTransferReceived = 0
			expectedFrameSequence = 1
			if err := writeResponseEnvelope(stdout, res); err != nil {
				return fmt.Errorf("write receive-start response: %w", err)
			}
			continue
		}

		if metadata.ToDelete != "" {
			err := validateRestrictedPath(metadata.ToDelete, restrictPath)
			if err == nil {
				err = deleteSubvolume(metadata.ToDelete, hostSpawn)
			}
			if err != nil {
				logf("deleteReceivedSnapshot: %v\n", err)
				logReceiveError(err)
				res.SetErr(err, false)
			}
		}

		if metadata.CleanupTarget {
			if target == nil {
				err := fmt.Errorf("receive metadata does not contain a target path")
				writeErr(res, stdout, err, true)
				return err
			}
			snaps, err := btrfs.GetIncompleteSnapshots(target.Path)
			if err != nil {
				logf("getIncompleteSnapshots: %v\n", err)
				logReceiveError(err)
				res.Error = fmt.Sprintf("%v", err)
				res.Bye = false
			}
			res.Garbled = snaps
			for _, snap := range snaps {
				if snap == "" {
					continue
				}
				fmt.Fprintf(stderr, "Deleting incomplete Snapshot %s\n", snap)
				logReceiveError(fmt.Errorf("Deleting incomplete Snapshot %s", snap))
				if err := deleteSubvolume(snap, hostSpawn); err != nil {
					logf("deleteReceivedSnapshot: %v\n", err)
					logReceiveError(err)
					res.SetErr(err, false)
				} else {
					logf("deleteReceivedSnapshot: %v\n", snap)
					fmt.Fprintf(stderr, "deleteReceivedSnapshot: %v\n", snap)
				}
			}
		}

		if metadata.ListHistory != "" {
			if metadata.VolPrefix == "" {
				err := fmt.Errorf("ListHistory: VolumePrefix not set!")
				logReceiveError(err)
				writeErr(res, stdout, err, true)
				return err
			} else if target == nil {
				err := fmt.Errorf("ListHistory: receive metadata does not contain a target path")
				logReceiveError(err)
				writeErr(res, stdout, err, true)
				return err
			} else {
				fe, err := btrfs.GetFileHistories(target.Path, metadata.VolPrefix, metadata.ListHistory)
				if err != nil {
					logReceiveError(err)
					writeErr(res, stdout, err, true)
					return err
				}
				res.History = fe
			}

		}

		if metadata.RetainTarget != "" {
			if target == nil {
				err := fmt.Errorf("receive metadata does not contain a target path")
				writeErr(res, stdout, err, true)
				return err
			}
			del, err := btrfs.CleanTargetSnapshots(target.Path, metadata.RetainTarget, metadata.RetainTargetMin, hostSpawn, metadata.VolPrefix, "")
			res.Cleaned = del
			if err != nil {
				writeErr(res, stdout, err, true)
				return err
			}
		}

		if err := writeResponseEnvelope(stdout, res); err != nil {
			return fmt.Errorf("write receive response: %w", err)
		}
		if metadata.Exit {
			return nil
		}
	}
}

func waitForReceiveLock(lock *flock.Flock, stream *bufio.Reader, input *os.File) error {
	pollFD := []unix.PollFd{{
		Fd:     int32(input.Fd()),
		Events: unix.POLLIN | unix.POLLHUP | unix.POLLERR,
	}}
	for {
		locked, err := lock.TryLock()
		if err != nil {
			return fmt.Errorf("try receive lock: %w", err)
		}
		if locked {
			return nil
		}
		if stream.Buffered() > 0 {
			return fmt.Errorf("unexpected request data while waiting for receive lock")
		}

		pollFD[0].Revents = 0
		ready, err := unix.Poll(pollFD, 100)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return fmt.Errorf("poll SSH input while waiting for receive lock: %w", err)
		}
		if ready == 0 {
			continue
		}
		switch {
		case pollFD[0].Revents&(unix.POLLHUP|unix.POLLNVAL) != 0:
			return fmt.Errorf("SSH input closed while waiting for receive lock: %w", io.EOF)
		case pollFD[0].Revents&unix.POLLERR != 0:
			return fmt.Errorf("SSH input failed while waiting for receive lock")
		case pollFD[0].Revents&unix.POLLIN != 0:
			return fmt.Errorf("unexpected request data while waiting for receive lock")
		}
	}
}

func validateRestrictedPath(targetPath, restrictPath string) error {
	if restrictPath == "" {
		return nil
	}
	if !filepath.IsAbs(restrictPath) {
		return fmt.Errorf("restrict path must be absolute")
	}
	restrictPath = filepath.Clean(restrictPath)
	targetPath = filepath.Clean(targetPath)
	relative, err := filepath.Rel(restrictPath, targetPath)
	if err != nil {
		return fmt.Errorf("compare receive and restrict paths: %w", err)
	}
	if relative == ".." || filepath.IsAbs(relative) || len(relative) >= 3 && relative[:3] == ".."+string(filepath.Separator) {
		return fmt.Errorf("receive target %q is outside restriction %q", targetPath, restrictPath)
	}
	return nil
}

func receivedSnapshotPath(targetPath, snapshotName string) (string, error) {
	if snapshotName == "." || snapshotName == ".." || filepath.Base(snapshotName) != snapshotName {
		return "", fmt.Errorf("invalid received snapshot name %q", snapshotName)
	}
	return filepath.Join(targetPath, snapshotName), nil
}

func deleteSubvolume(snapshotPath string, hostSpawn bool) error {
	stderr := stdio.GetStderr()
	var command *exec.Cmd
	if hostSpawn {
		command = exec.Command("host-spawn", "-no-pty", "btrfs", "subvolume", "delete", snapshotPath)
	} else {
		command = exec.Command("btrfs", "subvolume", "delete", snapshotPath)
	}
	command.Stdout = io.Discard
	command.Stderr = stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("cleanup incomplete received snapshot %q: %w", snapshotPath, err)
	}
	return nil
}

// getMetadata consumes the project envelope and returns the raw
// btrfs stream for btrfs receive. Raw btrfs streams remain supported.
func getMetadata(input *bufio.Reader) (*btrfs.ToReceiverMetadata, error) {
	prefix, err := input.Peek(len(btrfs.ReceiveEnvelopeMagic))
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("read receive envelope: %w", err)
	} else if err == io.EOF {
		return nil, err
	}
	if string(prefix) != btrfs.ReceiveEnvelopeMagic {
		return nil, fmt.Errorf("missing receive envelope")
	}
	if _, err := io.ReadFull(input, make([]byte, len(btrfs.ReceiveEnvelopeMagic))); err != nil {
		return nil, fmt.Errorf("read receive envelope magic: %w", err)
	}
	var metadataLength uint32
	if err := binary.Read(input, binary.LittleEndian, &metadataLength); err != nil {
		return nil, fmt.Errorf("read receive metadata length: %w", err)
	}
	if metadataLength == 0 || metadataLength > config.MaxEnvelopeMetadataSize {
		return nil, fmt.Errorf("invalid receive metadata length %d", metadataLength)
	}
	metadataBytes := make([]byte, metadataLength)
	if _, err := io.ReadFull(input, metadataBytes); err != nil {
		return nil, fmt.Errorf("read receive metadata: %w", err)
	}
	var metadata btrfs.ToReceiverMetadata
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		return nil, fmt.Errorf("decode receive metadata: %w", err)
	}
	return &metadata, nil
}

func getFlock(c *config.Config, target *config.TargetConfig) (lock *flock.Flock, err error) {
	stderr := stdio.GetStderr()
	lock = nil
	err = nil
	if target == nil {
		err = fmt.Errorf("target is nil")
		return
	}
	if c == nil {
		err = fmt.Errorf("config is nil")
		return
	}
	if c.Receiver == nil {
		err = fmt.Errorf("receiver is nil")
		return
	}
	if !c.Receiver.ExclusiveTargets {
		err = fmt.Errorf("exclusive targets not enabled")
		return
	}
	lockPath, err := btrfs.TargetLockPath(target.Path)
	if err != nil {
		return
	}
	fmt.Fprintf(stderr, "Try to take lock %s\n", lockPath)

	lock = flock.New(lockPath)
	return
}
