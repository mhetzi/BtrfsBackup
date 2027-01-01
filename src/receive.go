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
	"mhetzi/btrfsBackup/filetransfer"
	"mhetzi/btrfsBackup/sysd"
	"mhetzi/btrfsBackup/utils"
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
		if _, err := waitForReceivedParent(parentPath, 500*time.Millisecond); err != nil {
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

func waitForReceivedParent(parentPath string, timeout time.Duration) (os.FileInfo, error) {
	deadline := time.Now().Add(timeout)
	for {
		info, err := os.Stat(parentPath)
		if err == nil {
			return info, nil
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, err
		}
		time.Sleep(10 * time.Millisecond)
	}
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
	snapshotPath, err := receivedSnapshotPath(receiver.targetPath, receiver.receiveingSnapshot)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(snapshotPath); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("btrfs receive completed but snapshot %q was not created", snapshotPath)
		}
		return fmt.Errorf("check completed received snapshot %q: %w", snapshotPath, err)
	}
	return nil
}

func (receiver *BtrfsReceive) Abort(hostSpawn bool) error {
	receiver.cmd.WaitDelay = time.Second * 5
	_ = receiver.streamPipeWrite.Close()
	receiver.cancel()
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

func runReceiveMode(options config.CLIOptions, c *config.Config) error {
	stderr := stdio.GetStderr()

	if c != nil {
		units, err := sysd.NewSystemdUnits(c.SystemdUnits, nil)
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

	var binaryReceiver *filetransfer.BinaryReceiver = nil
	var binarySender *filetransfer.BinarySender = nil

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

		if binaryReceiver != nil {
			var err error
			res.FrameSequence, res.ReceiveWritten, res.TransferDone, res.TransferBytes, err = binaryReceiver.Process()
			logf("binary frame processed: frame=%d written=%d done=%t bytes=%d err=%v\n",
				res.FrameSequence, res.ReceiveWritten, res.TransferDone, res.TransferBytes, err)
			if err != nil {
				writeErr(res, stdout, err, true)
				logf("Error while Processing binaryFrame: %v", err)
				return err
			}

			if res.TransferDone {
				stdio.OutPrintf("receive(): Transfer done!\n")

				binaryReceiver = nil
				if receiver != nil {
					if finishErr := receiver.Finish(hostSpawn); finishErr != nil {
						res.TransferDone = false
						res.TransferBytes = 0
						writeErr(res, stdout, finishErr, true)
						logf("finish btrfs receive: %v", finishErr)
						return finishErr
					}
					receiver = nil
				}
			} else {
				continue
			}
		} else if binarySender != nil {
			final, err := binarySender.SendFrame()
			if final {
				stdio.OutPrintf("BS: SendFrame(): Final packet sent!\n")
				if err := binarySender.SendEndFrame(); err != nil {
					stdio.ErrPrintf("BS: SendFrame(): Final packet endframe: %v\n", err)
					logf("BS: SendFrame(): Final packet endframe: %v\n", err)

				}
				binarySender.Close()
				binarySender = nil
			} else if err != nil {
				str := fmt.Sprintf("BS: SendFrame(): %v\n", err)
				stdio.ErrPrintf(str)
				logf(str)
				res.Error = str
				binarySender.SendEndFrame()
				binarySender = nil
			} else {
				continue
			}
		} else {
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
					logf("%v", err)
					return err
				}
				if metadata.SizeBytes == 0 || metadata.SizeBytes > config.MaxBenchmarkTransferSize {
					err := fmt.Errorf(
						"benchmark size must be between 1 and %s",
						utils.FormatBytes(config.MaxBenchmarkTransferSize),
					)
					writeErr(res, stdout, err, true)
					logf("%v", err)
					return err
				}
				stdio.OutPrintf("NewBinaryReceiver in benchmark mode!\n")
				binaryReceiver = filetransfer.NewBinaryReceiver(stream, nil, os.Stdout)
				binaryReceiver.SetToBenchmark(metadata.SizeBytes)
				res.BinaryReady = true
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
					logf("%v", err)
					return err
				}
				if err := validateRestrictedPath(target.Path, restrictPath); err != nil {
					writeErr(res, stdout, err, true)
					logf("%v", err)
					return err
				}
			}

			if metadata.ListSnapshots {
				if target == nil {
					err := fmt.Errorf("receive metadata does not contain a target path")
					writeErr(res, stdout, err, true)
					logf("%v", err)
					return err
				}
				res.SnapshotList, err = btrfs.LsSnapshots(target.Path)
				if err != nil {
					logf("lsSnapshots: %v\n", err)
					writeErr(res, stdout, err, true)
					return err
				}
			}

			if metadata.GetFile != "" {
				if err := validateRestrictedPath(target.Path, metadata.GetFile); err != nil {
					res.BinaryReady = false
					res.Error = fmt.Sprintf("GetFile: %d not in target %d", metadata.GetFile, target.Path)
				} else {
					blockSize := metadata.UseBuffer
					if blockSize < 100 {
						blockSize = btrfs.MaxTransferChunkSize
					}
					if blockSize > btrfs.MaxTransferChunkSize {
						blockSize = btrfs.MaxTransferChunkSize
					}
					var fileSize int64
					binarySender, err, fileSize = filetransfer.NewFileBinarySender(os.Stdout, stream, metadata.GetFile, uint64(blockSize))
					res.TransferBytes = uint64(fileSize)
					res.BinaryReady = true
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
					logf("%v", err)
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
						logf("%v", err)
						writeErr(res, stdout, err, false)
						continue
					}
					logf("%v", err)
					writeErr(res, stdout, err, true)
					return err
				}

				binaryReceiver = filetransfer.NewBinaryReceiver(stream, receiver.streamPipeWrite, os.Stdout)
				binaryReceiver.SetToTransfer()
				stdio.OutPrintf("Switched to BinaryReceiver for %s\n", *metadata.Snapshot)

				res.BinaryReady = true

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
					logf("%v", err)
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

			if len(metadata.ListHistory) > 1 {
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
					fe, err := btrfs.GetFileHistories(target.Path, metadata.VolPrefix, metadata.ListHistory[0], utils.SimpleBoolFromYesNo(metadata.ListHistory[1]))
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

			if metadata.Exit {
				if binaryReceiver != nil || receiver != nil {
					err := fmt.Errorf("receiver session exit while a binary transfer is active")
					if receiver != nil {
						if abortErr := receiver.Abort(hostSpawn); abortErr != nil {
							err = errors.Join(err, fmt.Errorf("abort incomplete receive: %w", abortErr))
						}
						receiver = nil
					}
					binaryReceiver = nil
					writeErr(res, stdout, err, true)
					return err
				}
				if err := writeResponseEnvelope(stdout, res); err != nil {
					return fmt.Errorf("write receiver session exit response: %w", err)
				}
				return nil
			}
		}

		if err := writeResponseEnvelope(stdout, res); err != nil {
			return fmt.Errorf("write receive response: %w", err)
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
