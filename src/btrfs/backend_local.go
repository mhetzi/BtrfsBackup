package btrfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/report"
	"mhetzi/btrfsBackup/retention"

	"github.com/gofrs/flock"
)

type TryLockError struct {
	LockPath string
}

func (e *TryLockError) Error() string {
	return fmt.Sprintf("local target lock %q is already held by another process", e.LockPath)
}

type LocalBackend struct {
	target        config.TargetConfig
	volume        config.VolumeConfig
	stdout        io.Writer
	stderr        io.Writer
	ctx           context.Context
	callbacks     TransferCallbacks
	tryLock       bool
	SizeRefreshed bool
	pread         *ProgressReader
	reporter      *report.Report
}

// NewLocalBackend creates a backend that transfers snapshots to a local Btrfs target.
func NewLocalBackend(
	target config.TargetConfig,
	volume config.VolumeConfig,
	stdout, stderr io.Writer,
	ctx context.Context,
	callbacks TransferCallbacks,
	tryLock bool,
	reporer *report.Report,
) *LocalBackend {
	return &LocalBackend{
		target:    target,
		volume:    volume,
		stdout:    stdout,
		stderr:    stderr,
		ctx:       ctx,
		callbacks: callbacks,
		tryLock:   tryLock,
		reporter:  reporer,
	}
}

func (backend *LocalBackend) GetSnapshots() ([]string, error) {
	entries, err := os.ReadDir(backend.target.Path)
	if err != nil {
		return nil, fmt.Errorf("read target snapshot directory %q: %w", backend.target.Path, err)
	}

	snapshots := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			snapshots = append(snapshots, entry.Name())
		}
	}
	return snapshots, nil
}

func (backend *LocalBackend) GetVersion() (uint32, error) {
	return PROTO_VER, nil
}

func (backend *LocalBackend) Clean(retain, retainMin config.RetainString, keep string) (result CleanedSnapshots, resultErr error) {
	stderr := stdio.GetStderr()

	if strings.TrimSpace(string(retain)) == "" {
		return CleanedSnapshots{}, nil
	}
	unlock, err := backend.lockTarget(backend.tryLock)
	if err != nil {
		return CleanedSnapshots{}, err
	}
	if unlock != nil {
		defer func() {
			if err := unlock(); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("unlock local target: %w", err))
			}
		}()
	}
	deleted, err := CleanTargetSnapshots(backend.target.Path, retain, retainMin, false, backend.volume.Prefix, keep)
	if err != nil {
		return CleanedSnapshots{}, fmt.Errorf("clean target snapshots: %w", err)
	}

	garbled, err := GetIncompleteSnapshots(backend.target.Path)
	if err != nil {
		return CleanedSnapshots{}, fmt.Errorf("get incomplete snapshots: %w", err)
	}

	err = nil

	if len(garbled) > 0 {
		for _, snap := range garbled {
			fmt.Fprintf(stderr, "Deleting incomplete Snapshot %s\n", snap)
			err = DeleteSnapshots(false, []string{snap})
		}
	}

	return CleanedSnapshots{DeletedSnapshots: deleted, GarbledSnapshots: garbled}, err
}

func (b *LocalBackend) refreshProgressSize() {
	var size uint64
	err := filepath.WalkDir(b.volume.VolumePath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if !info.IsDir() {
			size += uint64(info.Size())
		}
		return nil

	})
	if err != nil {
		size = 0
		stdio.OutPrintf("Recalc Subvolume size for progressbar failed: %v\n", err)
	}
	if b.pread != nil {
		b.pread.total = size
	}
}

func (backend *LocalBackend) mySendProgressCallback(sent, total uint64, elapsed time.Duration, buffered, size int) {
	for _, callback := range backend.callbacks.Progress {
		callback(sent, total, elapsed, buffered, size)
	}
	progress := float64(sent) * 100 / float64(total)
	if progress >= 200 && !backend.SizeRefreshed {
		backend.SizeRefreshed = true
		go backend.refreshProgressSize()
	}
}

func (backend *LocalBackend) TransferSnapshot(snapshot SnapshotTransfer) (resultErr error) {
	if err := validateSnapshotTransfer(snapshot); err != nil {
		return err
	}
	unlock, err := backend.lockTarget(snapshot.SkipLocked)
	if err != nil {
		return err
	}
	if unlock != nil {
		defer func() {
			if err := unlock(); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("unlock local target: %w", err))
			}
		}()
	}
	if backend.callbacks.CurrentAction != nil {
		backend.callbacks.CurrentAction(fmt.Sprintf("Transferring snapshot %s", snapshot.Snapshot))
	}

	args := []string{"send"}
	if backend.volume.CompressStream {
		args = append(args, "--compressed-data")
	}
	if snapshot.Parent != "" {
		args = append(args, "-p", snapshot.Parent)
	}
	send := exec.CommandContext(backend.ctx, "btrfs", append(args, snapshot.Snapshot)...)
	send.Stderr = backend.stderr

	stream, err := send.StdoutPipe()
	if err != nil {
		return fmt.Errorf("create btrfs send pipe: %w", err)
	}
	receive := exec.CommandContext(backend.ctx, "btrfs", "receive", backend.target.Path)
	receive.Stdout = backend.stdout
	receive.Stderr = backend.stderr
	receiveInput, err := receive.StdinPipe()
	if err != nil {
		return fmt.Errorf("create btrfs receive input: %w", err)
	}

	if err := send.Start(); err != nil {
		return fmt.Errorf("start btrfs send: %w", err)
	}
	if err := receive.Start(); err != nil {
		_ = receiveInput.Close()
		_ = send.Process.Kill()
		_ = send.Wait()
		return fmt.Errorf("start btrfs receive: %w", err)
	}

	reader := NewProgressReader(stream, snapshot.IncerementalSize, backend.mySendProgressCallback)
	backend.pread = reader

	_, copyErr := io.Copy(receiveInput, reader)
	closeErr := receiveInput.Close()
	if copyErr != nil {
		_ = send.Process.Kill()
		_ = receive.Process.Kill()
	}
	sendErr := send.Wait()
	receiveErr := receive.Wait()
	if copyErr != nil {
		return fmt.Errorf("transfer snapshot stream: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close btrfs receive input: %w", closeErr)
	}
	if sendErr != nil {
		return fmt.Errorf("btrfs send: %w", sendErr)
	}
	if receiveErr != nil {
		var exitErr *exec.ExitError
		if errors.As(receiveErr, &exitErr) && exitErr.ExitCode() == ReceiveParentMissingExitCode {
			return ErrReceiveParentMissing
		}
		return fmt.Errorf("btrfs receive: %w", receiveErr)
	}
	if backend.reporter != nil {
		backend.reporter.Transmitted[backend.target.Name] = append(
			backend.reporter.Transmitted[backend.target.Name],
			report.TransmittedReportEntry{
				Snap:  snapshot.Snapshot,
				Bytes: uint64(reader.GetTotalSentBytes()),
			},
		)
	}
	return nil
}

func (backend *LocalBackend) lockTarget(skipLocked bool) (func() error, error) {
	if !backend.volume.ExclusiveTargets {
		return nil, nil
	}
	lockPath, err := TargetLockPath(backend.target.Path)
	if err != nil {
		return nil, fmt.Errorf("get local target lock path: %w", err)
	}
	stdio.OutPrintf("Try to Lock %s...", lockPath)
	unlock, err := acquireTargetLock(backend.ctx, lockPath, skipLocked)
	if err != nil {
		return nil, err
	}
	return unlock, nil
}

func acquireTargetLock(ctx context.Context, lockPath string, noBlock bool) (func() error, error) {
	lock := flock.New(lockPath)
	if noBlock {
		locked, err := lock.TryLock()
		if err != nil {
			return nil, fmt.Errorf("try lock local target lock %q: %w", lockPath, err)
		}
		if !locked {
			return nil, &TryLockError{LockPath: lockPath}
		}
		return lock.Unlock, nil
	}
	locked, err := lock.TryLockContext(ctx, 100*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("wait for local target lock %q: %w", lockPath, err)
	}
	if !locked {
		return nil, fmt.Errorf("failed to acquire local target lock %q", lockPath)
	}
	return lock.Unlock, nil
}

func (backend *LocalBackend) EndSession() error {
	return nil
}

func (backend *LocalBackend) GetFileHistories(target_path, prefix, relativPath string, doHashFiles bool) (fe []FileEntry, err error) {
	return GetFileHistories(target_path, prefix, relativPath, doHashFiles)
}

func (backend *LocalBackend) GetFile(abs_path string, copyInto *os.File) error {
	return GetFile(abs_path, copyInto, backend.mySendProgressCallback)
}

func (backend *LocalBackend) GetDeleted(parent string, child string) (fe []FileEntry, err error) {
	fe = make([]FileEntry, 0, 20)
	err = nil

	sc := NewCounter(stdio.GetStdout(), stdio.GetStderr(), false, backend.ctx)
	backend.callbacks.CurrentAction(fmt.Sprintf("Get deleted files for %s", child))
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

func (backend *LocalBackend) GetSnapshotsFiltered(prefix string) (entries []string, err error) {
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

var _ TransferBackend = (*LocalBackend)(nil)
