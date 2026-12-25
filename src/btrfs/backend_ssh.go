package btrfs

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/filetransfer"
	"mhetzi/btrfsBackup/report"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const PROTO_VER = 5
const maxTransferChunkSize = 8 << 20

const ReceiveEnvelopeMagic = "btrfs-backup-receive\x00"
const ResponseEnvelopeMagic = "btrfs-backup-response\x00"

const ReceiveLogTag = "btrfs-backup-receive"
const ReceiveParentMissingExitCode = 3
const ReceiveSnapshotExistsExitCode = 4

var ErrReceiveParentMissing = errors.New("receive parent snapshot is missing")
var ErrReceiveSnapshotExists = errors.New("receive snapshot already exists")

type ToReceiverMetadata struct {
	Version         uint32              `json:"version"`
	Snapshot        *string             `json:"snapshot,omitempty"`
	Parent          *string             `json:"parent,omitempty"`
	SizeBytes       uint64              `json:"size_bytes,omitempty"`
	TargetPath      string              `json:"target_path"`
	RetainTarget    config.RetainString `json:"retain_target,omitempty"`
	RetainTargetMin config.RetainString `json:"retain_target_min,omitempty"`
	UseBuffer       int32               `json:"use_buffer,omitempty"`
	ListSnapshots   bool                `json:"list_snapshots"`
	CleanupTarget   bool                `json:"cleanup_target,omitempty"`
	Exit            bool                `json:"exit,omitempty"`
	ToDelete        string              `json:"delete_subvol,omitempty"`
	BenchmarkStart  bool                `json:"benchmark_start,omitempty"`
	GetVersion      bool                `json:"get_version,omitempty"`
	VolPrefix       string              `json:"prefix,omitempty"`
	ListHistory     string              `json:"list_history,omitempty"` //Give Relative Path
}

type FromReceiverMetadata struct {
	Version        uint32      `json:"version"`
	SnapshotList   []string    `json:"ls_snaps,omitempty"`
	Error          string      `json:"error"`
	Garbled        []string    `json:"garbled,omitempty"`
	WaitingForLock bool        `json:"waiting_for_lock,omitempty"`
	Cleaned        []string    `json:"cleaned,omitempty"`
	SuccessSnap    string      `json:"last_successfull_snapshot,omitempty"`
	ReceiveWritten int         `json:"rec_wr,omitempty"`
	FrameSequence  uint64      `json:"frame_seq,omitempty"`
	TransferDone   bool        `json:"transfer_done,omitempty"`
	TransferBytes  uint64      `json:"transfer_bytes,omitempty"`
	History        []FileEntry `json:"history,omitempty"`
	Bye            bool        `json:"bye,omitempty"`
}

func (m *FromReceiverMetadata) SetErr(err error, exit bool) {
	m.Error = fmt.Sprintf("%v", err)
	m.Bye = exit
}

type StepCall func(step string)

// SSHBackend implements the TransferBackend interface for SSH-based snapshot transfers
type SSHBackend struct {
	stdout *io.Writer
	stderr *io.Writer

	target     config.TargetConfig
	volume     config.VolumeConfig
	parent_ctx context.Context
	callbacks  TransferCallbacks
	reporter   *report.Report

	ssh_process   *exec.Cmd
	ssh_out       *bufio.Reader
	ssh_in        io.WriteCloser
	ctx           *context.Context
	cancel        *context.CancelFunc
	SnapshotList  []string
	frameSequence uint64
}

// NewSSHBackend creates a new SSH backend for transferring snapshots
func NewSSHBackend(
	target config.TargetConfig,
	volume config.VolumeConfig,
	stdout *io.Writer,
	stderr *io.Writer,
	ctx context.Context,
	callbacks TransferCallbacks,
) (*SSHBackend, error) {
	backend := SSHBackend{
		target:     target,
		volume:     volume,
		parent_ctx: ctx,
		stdout:     stdout,
		stderr:     stderr,
		callbacks:  callbacks,
	}
	if target.Username == "" || target.Host == "" {
		return nil, fmt.Errorf("remote target requires username and host")
	}
	if err := backend.initSSH(); err != nil {
		return nil, err
	}
	return &backend, nil
}

func (ss *SSHBackend) receiveCommand() error {
	if ss.target.Username == "" || ss.target.Host == "" {
		return fmt.Errorf("remote target requires username and host")
	}
	address := ss.target.Username + "@" + ss.target.Host
	args := make([]string, 0, 4)

	if ss.target.Port != 0 {
		args = append(args, "-p", strconv.FormatUint(uint64(ss.target.Port), 10))
	}
	if ss.target.Key != "" {
		args = append(args, "-i", ss.target.Key)
	}
	args = append([]string{"-T"}, args...)
	args = append(args, address)
	ctx, cancel := context.WithCancel(ss.parent_ctx)
	ss.ctx = &ctx
	ss.cancel = &cancel
	command := exec.CommandContext(*ss.ctx, "ssh", args...)
	input, err := command.StdinPipe()
	if err != nil {
		return fmt.Errorf("create stdin pipe: %w", err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return fmt.Errorf("create stdout pipe: %w", err)
	}

	ss.ssh_in = input
	ss.ssh_out = bufio.NewReaderSize(stdout, 1024)
	command.Stderr = *ss.stderr
	if err := command.Start(); err != nil {
		input.Close()
		stdout.Close()
		cancel()
		return fmt.Errorf("start ssh process: %w", err)
	}
	ss.ssh_process = command

	return nil
}

func (sb *SSHBackend) waitSSH() error {
	if sb.ssh_process != nil {
		err := sb.ssh_process.Wait()
		sb.ssh_process = nil
		return err
	}
	return nil
}

func (sb *SSHBackend) initSSH() error {
	if sb.ssh_process != nil {
		return nil
	}
	return sb.receiveCommand()
}

// GetSnapshots returns the list of snapshots managed by this backend
func (sb *SSHBackend) GetSnapshots() (snaps []string, err error) {
	if sb.SnapshotList != nil {
		return sb.SnapshotList, nil
	}

	metadata := ToReceiverMetadata{
		Version:       PROTO_VER,
		ListSnapshots: true,
		TargetPath:    sb.target.Path,
	}

	if err := sb.writeReceiveEnvelope(metadata); err != nil {
		return nil, err
	}

	rmeta, err := sb.read_response()
	if err != nil {
		return nil, err
	}
	if err := receiverResponseError(rmeta); err != nil {
		return nil, err
	}
	if rmeta.SnapshotList == nil {
		rmeta.SnapshotList = make([]string, 0)
	}
	sb.SnapshotList = rmeta.SnapshotList
	return sb.SnapshotList, nil
}

func (sb *SSHBackend) progressWriterCallback(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	for _, c := range sb.callbacks.Progress {
		c(sent, total, elapsed, buff_unread, buff_size)
	}
}

// TransferSnapshot transfers a single snapshot to the target
func (sb *SSHBackend) TransferSnapshot(snap SnapshotTransfer) (err error) {
	if err := validateSnapshotTransfer(snap); err != nil {
		return err
	}
	if sb.callbacks.CurrentAction != nil {
		sb.callbacks.CurrentAction(fmt.Sprintf("Transferring snapshot %s", snap.Snapshot))
	}

	snapshotName := filepath.Base(snap.Snapshot)
	parentName := ""
	if snap.Parent != "" {
		parentName = filepath.Base(snap.Parent)
	}
	metaStart := ToReceiverMetadata{
		Version:    PROTO_VER,
		Snapshot:   &snapshotName,
		TargetPath: sb.target.Path,
		Parent:     &parentName,
	}
	blockSize := sb.target.Buffersize
	if blockSize < 100 {
		blockSize = maxTransferChunkSize
	}
	if blockSize > maxTransferChunkSize {
		blockSize = maxTransferChunkSize
	}
	if sb.target.Buffersize > 0 && sb.target.Buffersize <= uint64((int32(^uint32(0)>>1))/2) {
		metaStart.UseBuffer = int32(sb.target.Buffersize * 2)
	}

	sendArgs := []string{"send"}
	if sb.volume.CompressStream {
		sendArgs = append(sendArgs, "--compressed-data")
	}
	if snap.Parent != "" {
		sendArgs = append(sendArgs, "-p", snap.Parent)
	}
	sendArgs = append(sendArgs, snap.Snapshot)
	btrfsSend := exec.CommandContext(*sb.ctx, "btrfs", sendArgs...)
	btrfsSend.Stderr = *sb.stderr
	sendOutput, err := btrfsSend.StdoutPipe()
	if err != nil {
		return fmt.Errorf("create btrfs send pipe: %w", err)
	}

	if err := sb.writeReceiveEnvelope(metaStart); err != nil {
		return err
	}
	startResponse, err := sb.read_response()
	if err != nil {
		sb.Cancel()
		return err
	}
	if err := receiverResponseError(startResponse); err != nil {
		return err
	}
	if err := btrfsSend.Start(); err != nil {
		sb.Cancel()
		return fmt.Errorf("start btrfs send: %w", err)
	}

	buf_send := bufio.NewReaderSize(sendOutput, int(blockSize*8))

	data := make([]byte, int(blockSize))
	started := time.Now()
	var sent uint64
	sb.frameSequence = 1
	for {
		// stdio.OutPrintf("TransferSnapshot() for sequence %d\n", sb.frameSequence)
		n, final, readErr := readTransferChunk(buf_send, data)
		if n > 0 {
			if err := sb.sendDataFrame(sb.frameSequence, data[:n]); err != nil {
				_ = btrfsSend.Process.Kill()
				_ = btrfsSend.Wait()
				sb.Cancel()
				return err
			}
			sent += uint64(n)
			sb.frameSequence++
			sb.progressWriterCallback(sent, snap.IncerementalSize, time.Since(started), buf_send.Buffered(), len(data))
		}
		if readErr != nil && !final {
			_ = btrfsSend.Process.Kill()
			_ = btrfsSend.Wait()
			sb.Cancel()
			return fmt.Errorf("read btrfs send stream: %w", readErr)
		}
		if final {
			stdio.OutPrintf("Final packet!\n")
			break
		}
	}

	sendErr := btrfsSend.Wait()
	if sendErr != nil {
		fmt.Fprintf(*sb.stderr, "btrfs send ended before transfer completion at %d sent bytes: %v\n", sent, sendErr)
		sb.Cancel()
		return fmt.Errorf("btrfs send: %w", sendErr)
	}
	if err := sb.sendEndFrame(sb.frameSequence, sent); err != nil {
		sb.Cancel()
		return err
	}

	if sb.reporter != nil {
		sb.reporter.Transmitted[sb.target.Name] = append(
			sb.reporter.Transmitted[sb.target.Name],
			snap.Snapshot,
		)
	}
	sb.SnapshotList = append(sb.SnapshotList, filepath.Base(snap.Snapshot))
	return nil
}

func readTransferChunk(reader io.Reader, buffer []byte) (int, bool, error) {
	n, err := io.ReadFull(reader, buffer)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return n, true, nil
	}
	return n, false, err
}

func (sb *SSHBackend) sendDataFrame(sequence uint64, data []byte) error {
	if err := filetransfer.WriteTransferFrame(sb.ssh_in, filetransfer.TransferFrame{
		Type:     filetransfer.TransferFrameData,
		Sequence: sequence,
		Payload:  data,
	}); err != nil {
		return err
	}

	retry := true
	var response *FromReceiverMetadata

	for {
		var err error = nil
		response, err = sb.read_response()
		if err != nil {
			return err
		}
		if err := receiverResponseError(response); err != nil {
			return err
		}
		if response.FrameSequence != sequence {
			if retry {
				retry = false
				continue
			}
			return fmt.Errorf(
				"receiver acknowledged frame %d, expected %d; sender and receiver binaries may use incompatible transfer protocols",
				response.FrameSequence,
				sequence,
			)
		}
		break
	}

	if response.ReceiveWritten != len(data) {
		return fmt.Errorf("receiver accepted %d bytes for frame %d, expected %d", response.ReceiveWritten, sequence, len(data))
	}
	// stdio.OutPrintf("sendDataFrame() Sent %d Bytes with framesequence: %d\n", len(data), sequence)
	return nil
}

func (sb *SSHBackend) sendEndFrame(sequence uint64, expectedBytes uint64) error {
	stdio.OutPrintf("Sending endframe! After %v Bytes.", expectedBytes)
	if err := filetransfer.WriteTransferFrame(sb.ssh_in, filetransfer.TransferFrame{
		Type:     filetransfer.TransferFrameEnd,
		Sequence: sequence,
	}); err != nil {
		return err
	}
	retry := true
	var response *FromReceiverMetadata

	for {
		var err error = nil
		response, err = sb.read_response()
		if err != nil {
			return err
		}
		if err := receiverResponseError(response); err != nil {
			return err
		}
		if response.FrameSequence != sequence {
			if retry {
				retry = false
				continue
			}
			return fmt.Errorf("receiver acknowledged end frame %d, expected %d", response.FrameSequence, sequence)
		}
		break
	}
	if !response.TransferDone {
		return fmt.Errorf("receiver did not confirm successful transfer completion")
	}
	if response.TransferBytes != expectedBytes {
		return fmt.Errorf("receiver completed %d bytes, sender sent %d", response.TransferBytes, expectedBytes)
	}
	return nil
}

func (sb *SSHBackend) BenchmarkTransfer(size uint64, blockSize int, payload []byte) (time.Duration, error) {
	if size == 0 || size > config.MaxBenchmarkTransferSize {
		return 0, fmt.Errorf("benchmark size must be between 1 and %s", FormatBytes(config.MaxBenchmarkTransferSize))
	}
	if blockSize <= 0 || blockSize > maxTransferChunkSize {
		return 0, fmt.Errorf("benchmark block size must be between 1 and %s", FormatBytes(maxTransferChunkSize))
	}
	if len(payload) < blockSize {
		return 0, fmt.Errorf("benchmark payload length %d is smaller than block size %d", len(payload), blockSize)
	}

	start := ToReceiverMetadata{
		Version:        PROTO_VER,
		SizeBytes:      size,
		BenchmarkStart: true,
	}
	if err := sb.writeReceiveEnvelope(start); err != nil {
		return 0, err
	}
	response, err := sb.read_response()
	if err != nil {
		return 0, err
	}
	if err := receiverResponseError(response); err != nil {
		return 0, err
	}

	started := time.Now()
	var sent uint64
	sb.frameSequence = 1
	for sent < size {
		fmt.Fprintf(os.Stderr, "\r\033[K%d / %d", sent, size)
		chunkSize := uint64(blockSize)
		if remaining := size - sent; remaining < chunkSize {
			chunkSize = remaining
		}

		if err := sb.sendDataFrame(sb.frameSequence, payload[:int(chunkSize)]); err != nil {
			return 0, err
		}
		sent += chunkSize
		sb.frameSequence++
	}

	if err := sb.sendEndFrame(sb.frameSequence, sent); err != nil {
		return 0, err
	}
	return time.Since(started), nil
}

func (sb *SSHBackend) GetVersion() (uint32, error) {
	// GetVersion returns the protocol version used by this backend
	// TODO: This function should be implemented to return the actual protocol version.
	meta := ToReceiverMetadata{
		Version: PROTO_VER,
	}
	err := sb.writeReceiveEnvelope(meta)
	if err != nil {
		return 0, err
	}
	response, err := sb.read_response()
	if err != nil {
		return 0, err
	}
	return response.Version, nil
}

// DeleteSnapshot deletes a snapshot from the target
func (sb *SSHBackend) DeleteSnapshot(snap []string) {
	if sb.callbacks.CurrentAction != nil {
		sb.callbacks.CurrentAction(fmt.Sprintf("Deleting snapshot %s on target", snap))
	}

	meta := ToReceiverMetadata{
		Version:  PROTO_VER,
		ToDelete: snap[0],
	}
	sb.writeReceiveEnvelope(meta)

	if sb.reporter != nil {
		for _, snap := range snap {
			sb.reporter.Deleted[sb.target.Name] = append(
				sb.reporter.Deleted[sb.target.Name],
				snap,
			)
		}
	}
}

// Clean removes old snapshots based on retention policies
func (sb *SSHBackend) Clean(retain, retain_min config.RetainString, _ string) (CleanedSnapshots, error) {
	if sb.callbacks.CurrentAction != nil {
		sb.callbacks.CurrentAction(fmt.Sprintf("Cleaning target %s", sb.target.Name))
	}

	meta := ToReceiverMetadata{
		Version:         PROTO_VER,
		TargetPath:      sb.target.Path,
		CleanupTarget:   true,
		RetainTarget:    retain,
		RetainTargetMin: retain_min,
		VolPrefix:       sb.volume.Prefix,
	}
	err := sb.writeReceiveEnvelope(meta)
	if err != nil {
		return CleanedSnapshots{}, err
	}
	response, err := sb.read_response()
	if err != nil {
		return CleanedSnapshots{}, err
	}
	return CleanedSnapshots{
		GarbledSnapshots: response.Garbled,
		DeletedSnapshots: response.Cleaned,
	}, receiverResponseError(response)
}

// EndSession closes the backend session and cleans up resources
func (sb *SSHBackend) EndSession() error {
	if sb.callbacks.CurrentAction != nil {
		sb.callbacks.CurrentAction(fmt.Sprintf("Closing session with %s", sb.target.Name))
	}

	var closeErr error
	if sb.ssh_in != nil {
		if err := sb.writeReceiveEnvelope(ToReceiverMetadata{
			Version: PROTO_VER,
			Exit:    true,
		}); err != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("send receiver session exit: %w", err))
		} else {
			response, err := sb.read_response()
			if err == nil {
				if err := receiverResponseError(response); err != nil {
					closeErr = errors.Join(closeErr, fmt.Errorf("receiver session exit: %w", err))
				}
			}
		}
	}
	if sb.ssh_in != nil {
		closeErr = errors.Join(closeErr, sb.ssh_in.Close())
		sb.ssh_in = nil
	}
	if closeErr != nil && sb.cancel != nil {
		var cf context.CancelFunc = *sb.cancel
		cf()
	}
	waitErr := sb.waitSSH()
	if sb.cancel != nil {
		var cf context.CancelFunc = *sb.cancel
		cf()
		sb.cancel = nil
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("close ssh input: %w", closeErr)
	}
	return errors.Join(closeErr, waitErr)
}

// SetReporter sets the report instance for tracking events
func (sb *SSHBackend) SetReporter(rep *report.Report) {
	sb.reporter = rep
}

// Cancel cancels any ongoing operations
func (sb *SSHBackend) Cancel() {
	if sb.cancel != nil {
		var cf context.CancelFunc = *sb.cancel
		cf()
	}
}

// GetContext returns the context for this backend
func (sb *SSHBackend) GetContext() *context.Context {
	return sb.ctx
}

// SetCallbacks updates the transfer callbacks
func (sb *SSHBackend) SetCallbacks(callbacks TransferCallbacks) {
	sb.callbacks = callbacks
}

// GetTarget returns the SSH target configuration
func (sb *SSHBackend) GetTarget() config.TargetConfig {
	return sb.target
}

// WriteOutput writes output to the specified writer (for logging/debugging)
func (sb *SSHBackend) PrintOut(format string, args ...interface{}) error {
	_, err := fmt.Fprintf(*sb.stdout, format, args...)
	return err
}

// WriteOutput writes output to the specified writer (for logging/debugging)
func (sb *SSHBackend) PrintErr(format string, args ...interface{}) error {
	_, err := fmt.Fprintf(*sb.stderr, format, args...)
	return err
}

func (sb *SSHBackend) writeReceiveEnvelope(metadata ToReceiverMetadata) error {
	data, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode receive metadata: %w", err)
	}
	if _, err := io.WriteString(sb.ssh_in, ReceiveEnvelopeMagic); err != nil {
		return fmt.Errorf("write receive envelope magic: %w", err)
	}
	if err := binary.Write(sb.ssh_in, binary.LittleEndian, uint32(len(data))); err != nil {
		return fmt.Errorf("write receive metadata length: %w", err)
	}
	if _, err = sb.ssh_in.Write(data); err != nil {
		return fmt.Errorf("write receive metadata: %w", err)
	}
	return nil
}

func (sb *SSHBackend) read_response() (*FromReceiverMetadata, error) {
	prefix, err := sb.ssh_out.Peek(len(ResponseEnvelopeMagic))
	if err != nil {
		if err == io.EOF && len(prefix) == 0 {
			return nil, fmt.Errorf("remote receiver closed the SSH output before sending a response; its btrfsBackup server may be outdated or crashed, update/check the server binary: %w", err)
		}
		if err == io.EOF {
			return nil, fmt.Errorf("remote receiver sent an incomplete response envelope %q; its btrfsBackup server may be outdated, crashed, or writing to stdout, update/check the server binary and forced command: %w", prefix, err)
		}
		return nil, fmt.Errorf("read response envelope: %w", err)
	}
	if string(prefix) != ResponseEnvelopeMagic {
		return nil, fmt.Errorf("remote receiver sent unexpected data instead of a response envelope (%q); its btrfsBackup server may be outdated, crashed, or writing to stdout, update/check the server binary and forced command", prefix)
	}
	if read_bytes, err := io.ReadFull(sb.ssh_out, make([]byte, len(ResponseEnvelopeMagic))); err != nil {
		return nil, fmt.Errorf("read response envelope magic: %w", err)
	} else if read_bytes != len(ResponseEnvelopeMagic) {
		return nil, fmt.Errorf("read response envelope magic: expected %d bytes, got %d", len(ResponseEnvelopeMagic), read_bytes)
	}
	var metadataLength uint32
	if err := binary.Read(sb.ssh_out, binary.LittleEndian, &metadataLength); err != nil {
		return nil, fmt.Errorf("read response metadata length: %w", err)
	}
	if metadataLength == 0 || metadataLength > config.MaxEnvelopeMetadataSize {
		return nil, fmt.Errorf("invalid response metadata length %d", metadataLength)
	}
	metadataBytes := make([]byte, metadataLength)
	read_bytes, err := io.ReadFull(sb.ssh_out, metadataBytes)
	if err != nil {
		return nil, fmt.Errorf("read response metadata: %w", err)
	}
	var metadata FromReceiverMetadata
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		return nil, fmt.Errorf("decode response metadata: %w | read %d bytes [%v] | expected %d; the remote btrfsBackup server may use an incompatible protocol, update/check the server binary", err, read_bytes, metadataBytes, metadataLength)
	}
	if metadata.Version != PROTO_VER {
		if metadata.Version < PROTO_VER {
			return nil, fmt.Errorf("remote server protocol version %d is older than client protocol version %d; update btrfsBackup on the server", metadata.Version, PROTO_VER)
		}
		return nil, fmt.Errorf("remote server protocol version %d is newer than client protocol version %d; update btrfsBackup on the client", metadata.Version, PROTO_VER)
	}

	return &metadata, nil
}

func receiverResponseError(response *FromReceiverMetadata) error {
	if response == nil || response.Error == "" {
		return nil
	}
	switch {
	case strings.Contains(response.Error, ErrReceiveParentMissing.Error()):
		return ErrReceiveParentMissing
	case strings.Contains(response.Error, ErrReceiveSnapshotExists.Error()):
		return ErrReceiveSnapshotExists
	default:
		return fmt.Errorf("receiver: %s", response.Error)
	}
}

func (ss *SSHBackend) RemoteTargetSnaphotExists(snapshotName string) (contains bool, err error) {
	fp := filepath.Base(snapshotName)

	if ss.SnapshotList == nil {
		_, err = ss.GetSnapshots()
	}
	if ss.SnapshotList != nil {
		contains = slices.Contains(ss.SnapshotList, fp)
	}
	return
}

func (backend *SSHBackend) GetFileHistories(target_path, prefix, relativPath string) (fe []FileEntry, err error) {
	if backend.callbacks.CurrentAction != nil {
		backend.callbacks.CurrentAction(fmt.Sprintf("Cleaning target %s", backend.target.Name))
	}

	meta := ToReceiverMetadata{
		Version:     PROTO_VER,
		TargetPath:  backend.target.Path,
		VolPrefix:   backend.volume.Prefix,
		ListHistory: relativPath,
	}

	err = backend.writeReceiveEnvelope(meta)
	if err != nil {
		return nil, err
	}

	response, err := backend.read_response()
	return response.History, err
}

func (backend *SSHBackend) GetFile(abs_path string, copyInto *os.File) error {

	return nil
}

var _ TransferBackend = (*SSHBackend)(nil)
