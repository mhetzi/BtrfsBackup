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
	"mhetzi/btrfsBackup/retention"
	"mhetzi/btrfsBackup/utils"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const PROTO_VER = 5
const MaxTransferChunkSize = 8 << 20

const ReceiveEnvelopeMagic = "btrfs-backup-receive\x00"
const ResponseEnvelopeMagic = "btrfs-backup-response\x00"

const ReceiveLogTag = "btrfs-backup-receive"
const ReceiveParentMissingExitCode = 3
const ReceiveSnapshotExistsExitCode = 4

var ErrReceiveParentMissing = errors.New("receive parent snapshot is missing")
var ErrReceiveSnapshotExists = errors.New("receive snapshot already exists")
var ErrBinaryNotDoneError = errors.New("receive not done with binary transfer")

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
	ListHistory     []string            `json:"list_history,omitempty"` //Give Relative Path
	GetFile         string              `json:"full_path,omitempty"`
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
	BinaryReady    bool        `json:"binary_ready,omitempty"`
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

	ssh_process  *exec.Cmd
	ssh_out      *bufio.Reader
	ssh_in       io.WriteCloser
	ctx          *context.Context
	cancel       *context.CancelFunc
	SnapshotList []string
}

// NewSSHBackend creates a new SSH backend for transferring snapshots
func NewSSHBackend(
	target config.TargetConfig,
	volume config.VolumeConfig,
	stdout *io.Writer,
	stderr *io.Writer,
	ctx context.Context,
	callbacks TransferCallbacks,
	reporter *report.Report,
) (*SSHBackend, error) {
	backend := SSHBackend{
		target:     target,
		volume:     volume,
		parent_ctx: ctx,
		stdout:     stdout,
		stderr:     stderr,
		callbacks:  callbacks,
		reporter:   reporter,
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
		blockSize = MaxTransferChunkSize
	}
	if blockSize > MaxTransferChunkSize {
		blockSize = MaxTransferChunkSize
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
	sender := filetransfer.NewBinarySender(sb.ssh_in, buf_send, sb.ssh_out, int64(snap.IncerementalSize), blockSize)

	started := time.Now()
	for {
		// stdio.OutPrintf("TransferSnapshot() for sequence %d\n", sb.frameSequence)
		final, readErr := sender.SendFrame()
		if readErr != nil {
			_ = btrfsSend.Process.Kill()
			_ = btrfsSend.Wait()
			sender.Close()
			sb.Cancel()
			return err
		}
		sb.progressWriterCallback(uint64(sender.Sent), snap.IncerementalSize, time.Since(started), buf_send.Buffered(), int(blockSize))

		if final {
			stdio.OutPrintf("Final packet!\n")
			break
		}
	}

	sendErr := btrfsSend.Wait()
	if sendErr != nil {
		fmt.Fprintf(*sb.stderr, "btrfs send ended before transfer completion at %d sent bytes: %v\n", sender.Sent, sendErr)
		sb.Cancel()
		return fmt.Errorf("btrfs send: %w", sendErr)
	}
	if err := sender.SendEndFrame(); err != nil {
		sb.Cancel()
		return err
	}
	response, err := sb.read_response()
	if err != nil {
		return err
	}

	if !response.TransferDone {
		stdio.ErrPrintf("Transfer done, but transfer not done?!?")
		return ErrBinaryNotDoneError
	}

	if sb.reporter != nil {
		sb.reporter.Transmitted[sb.target.Name] = append(
			sb.reporter.Transmitted[sb.target.Name],
			report.TransmittedReportEntry{
				Snap:  snap.Snapshot,
				Bytes: uint64(sender.Sent),
			},
		)
	}
	sb.SnapshotList = append(sb.SnapshotList, filepath.Base(snap.Snapshot))
	return nil
}

func (sb *SSHBackend) BenchmarkTransfer(size uint64, blockSize int, payload []byte) (time.Duration, error) {
	if size == 0 || size > config.MaxBenchmarkTransferSize {
		return 0, fmt.Errorf("benchmark size must be between 1 and %s", utils.FormatBytes(config.MaxBenchmarkTransferSize))
	}
	if blockSize <= 0 || blockSize > MaxTransferChunkSize {
		return 0, fmt.Errorf("benchmark block size must be between 1 and %s", utils.FormatBytes(MaxTransferChunkSize))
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
	stdio.OutPrintf("Benchmark start got response: %v\n", response)

	if !response.BinaryReady {
		stdio.ErrPrintf("BinaryReceiver reported not Ready")
		return 0, err
	}

	if err := receiverResponseError(response); err != nil {
		return 0, err
	}

	started := time.Now()

	sender := filetransfer.NewBinarySender(sb.ssh_in, nil, sb.ssh_out, int64(size), uint64(blockSize))
	err = sender.Benchmark(payload, blockSize)
	sender.Close()
	if err != nil {
		return 0, err
	}

	response, err = sb.read_response()
	if err != nil {
		return 0, err
	}

	if !response.TransferDone {
		stdio.ErrPrintf("Benchmark done, but transfer not done?!?")
		return 0, ErrBinaryNotDoneError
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

func (backend *SSHBackend) GetFileHistories(target_path, prefix, relativPath string, doHashFiles bool) (fe []FileEntry, err error) {
	if backend.callbacks.CurrentAction != nil {
		backend.callbacks.CurrentAction(fmt.Sprintf("Listing File Versions %s", backend.target.Name))
	}

	meta := ToReceiverMetadata{
		Version:     PROTO_VER,
		TargetPath:  backend.target.Path,
		VolPrefix:   backend.volume.Prefix,
		ListHistory: []string{relativPath, utils.YesNoFromBool(doHashFiles)},
	}

	err = backend.writeReceiveEnvelope(meta)
	if err != nil {
		return nil, err
	}

	response, err := backend.read_response()
	if response == nil || err != nil {
		return nil, err
	}
	return response.History, err
}

func (backend *SSHBackend) GetFile(abs_path string, copyInto *os.File) error {

	meta := ToReceiverMetadata{
		Version:    PROTO_VER,
		GetFile:    abs_path,
		TargetPath: backend.target.Path,
		VolPrefix:  backend.volume.Prefix,
		UseBuffer:  int32(backend.target.Buffersize),
	}

	err := backend.writeReceiveEnvelope(meta)
	if err != nil {
		return err
	}

	response, err := backend.read_response()
	if !response.BinaryReady {
		stdio.ErrPrintf("ssh.GetFile(%s): Binary not ready! E: %s\n", abs_path, response.Error)
	}

	bs := filetransfer.NewBinaryReceiver(backend.ssh_out, copyInto, backend.ssh_in)
	bs.SetToTransfer()

	start := time.Now()

	for {
		FrameSequence, _, TransferDone, TransferBytes, err := bs.Process()
		backend.progressWriterCallback(TransferBytes, response.TransferBytes, time.Since(start), 0, 0)
		stdio.OutPrintf("GetFile(): Read %d chunk, written %d bytes, isDone: %t, err: %v\n", FrameSequence, TransferBytes, TransferDone, err)
		if TransferDone {
			stdio.OutPrintf("GetFile(%s): File transfered!", abs_path)
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (backend *SSHBackend) mySendProgressCallback(sent, total uint64, elapsed time.Duration, buffered, size int) {
	for _, callback := range backend.callbacks.Progress {
		callback(sent, total, elapsed, buffered, size)
	}
}

func (backend *SSHBackend) GetDeleted(parent string, child string) (fe []FileEntry, err error) {
	fe = make([]FileEntry, 0, 20)
	err = nil

	sc := NewCounter(stdio.GetStdout(), stdio.GetStderr(), false, *backend.ctx)
	if backend.callbacks.CurrentAction != nil {
		backend.callbacks.CurrentAction(fmt.Sprintf("Get deleted files for %s", child))
	}
	err = sc.Start(parent, child, nil)
	if err != nil {
		return
	}
	defer sc.Wait()

	ts, _ := retention.ParseSnapshotTimestamp(child)

	files, err := sc.GetDeletedFiles(func(Path string, lastProgress *time.Time, start time.Time, foundCount uint64) {
		backend.mySendProgressCallback(foundCount, 0, time.Since(start), 0, 0)
	})
	if err != nil {
		return
	}

	for _, file := range files {
		fe = append(fe, FileEntry{
			FullPath: file,
			Created:  ts,
			SnapTime: ts,
		})
	}
	return
}

func (backend *SSHBackend) GetSnapshotsFiltered(prefix string) (entries []string, err error) {
	entries = make([]string, 0, 5)

	snaps, err := backend.GetSnapshots()
	if err != nil {
		return
	}

	for _, ent := range snaps {
		base := path.Base(ent)
		if strings.HasPrefix(base, prefix) {
			entries = append(entries, ent)
		}
	}
	return
}

var _ TransferBackend = (*SSHBackend)(nil)
