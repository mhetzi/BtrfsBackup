package btrfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"mhetzi/btrfsBackup/config"

	"github.com/gofrs/flock"
)

type TryLockError struct {
	LockPath string
}

func (e *TryLockError) Error() string {
	return fmt.Sprintf("local target lock %q is already held by another process", e.LockPath)
}

type LocalBackend struct {
	target    config.TargetConfig
	volume    config.VolumeConfig
	stdout    io.Writer
	stderr    io.Writer
	ctx       context.Context
	callbacks TransferCallbacks
	tryLock   bool
}

// NewLocalBackend creates a backend that transfers snapshots to a local Btrfs target.
func NewLocalBackend(
	target config.TargetConfig,
	volume config.VolumeConfig,
	stdout, stderr io.Writer,
	ctx context.Context,
	callbacks TransferCallbacks,
	tryLock bool,
) *LocalBackend {
	return &LocalBackend{
		target:    target,
		volume:    volume,
		stdout:    stdout,
		stderr:    stderr,
		ctx:       ctx,
		callbacks: callbacks,
		tryLock:   tryLock,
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

func (backend *LocalBackend) Clean(retain, retainMin string) (result CleanedSnapshots, resultErr error) {
	if strings.TrimSpace(retain) == "" {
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
	rules, err := parseTargetRetention(retain)
	if err != nil {
		return CleanedSnapshots{}, fmt.Errorf("parse target retention: %w", err)
	}
	minimumAge, err := parseTargetMinimumAge(retainMin)
	if err != nil {
		return CleanedSnapshots{}, fmt.Errorf("parse minimum target age: %w", err)
	}
	entries, err := os.ReadDir(backend.target.Path)
	if err != nil {
		return CleanedSnapshots{}, fmt.Errorf("read target snapshot directory %q: %w", backend.target.Path, err)
	}

	now := time.Now()
	type snapshot struct {
		path    string
		created time.Time
	}
	snapshots := make([]snapshot, 0, len(entries))

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		created, ok := parseTargetSnapshotTime(entry.Name())
		if ok {
			snapshots = append(snapshots, snapshot{
				path:    filepath.Join(backend.target.Path, entry.Name()),
				created: created,
			})
		}
	}
	sort.Slice(snapshots, func(i, j int) bool {
		return snapshots[i].created.After(snapshots[j].created)
	})

	kept := make(map[byte]int)
	toDelete, err := GetIncompleteSnapshots(backend.target.Path)
	if err != nil {
		return CleanedSnapshots{}, fmt.Errorf("get incomplete snapshots: %w", err)
	}
	for _, snapshot := range snapshots {
		age := now.Sub(snapshot.created)
		if age < minimumAge {
			continue
		}
		unit := targetSnapshotAgeUnit(age)
		limit, configured := rules[unit]
		if !configured {
			limit = 1
		}
		if kept[unit] < limit {
			kept[unit]++
			continue
		}
		toDelete = append(toDelete, snapshot.path)
	}

	deleted := make([]string, 0, len(toDelete))
	for _, snapshotPath := range toDelete {
		command := exec.CommandContext(backend.ctx, "btrfs", "subvolume", "delete", snapshotPath)
		command.Stderr = backend.stderr
		if err := command.Run(); err != nil {
			return CleanedSnapshots{DeletedSnapshots: deleted}, fmt.Errorf("delete target snapshot %q: %w", snapshotPath, err)
		}
		deleted = append(deleted, snapshotPath)
	}
	return CleanedSnapshots{DeletedSnapshots: deleted}, nil
}

func parseTargetRetention(value string) (map[byte]int, error) {
	rules := make(map[byte]int)
	for _, token := range strings.Fields(value) {
		if len(token) < 2 {
			return nil, fmt.Errorf("invalid retention rule %q", token)
		}
		unit := token[len(token)-1]
		if !strings.ContainsRune("ymwdh", rune(unit)) {
			return nil, fmt.Errorf("invalid retention unit in %q", token)
		}
		count, err := strconv.Atoi(token[:len(token)-1])
		if err != nil || count < 1 {
			return nil, fmt.Errorf("invalid retention count in %q", token)
		}
		if _, exists := rules[unit]; exists {
			return nil, fmt.Errorf("duplicate retention unit %q", token)
		}
		rules[unit] = count
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("retention rules are empty")
	}
	return rules, nil
}

func parseTargetMinimumAge(value string) (time.Duration, error) {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return 0, nil
	}
	if len(fields) != 1 || len(fields[0]) < 2 {
		return 0, fmt.Errorf("invalid minimum age %q", value)
	}
	count, err := strconv.ParseInt(fields[0][:len(fields[0])-1], 10, 64)
	if err != nil || count < 0 {
		return 0, fmt.Errorf("invalid minimum age %q", value)
	}
	switch fields[0][len(fields[0])-1] {
	case 'h':
		return time.Duration(count) * time.Hour, nil
	case 'd':
		return time.Duration(count) * 24 * time.Hour, nil
	case 'w':
		return time.Duration(count) * 7 * 24 * time.Hour, nil
	default:
		return 0, fmt.Errorf("invalid minimum age unit in %q", value)
	}
}

func parseTargetSnapshotTime(name string) (time.Time, bool) {
	return ParseSnapshotTimestamp(name)
}

func targetSnapshotAgeUnit(age time.Duration) byte {
	switch {
	case age < 24*time.Hour:
		return 'h'
	case age < 7*24*time.Hour:
		return 'd'
	case age < 31*24*time.Hour:
		return 'w'
	case age < 365*24*time.Hour:
		return 'm'
	default:
		return 'y'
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

	progress := func(sent, total uint64, elapsed time.Duration, buffered, size int) {
		for _, callback := range backend.callbacks.Progress {
			callback(sent, total, elapsed, buffered, size)
		}
	}
	reader := NewProgressReader(stream, snapshot.IncerementalSize, progress)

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

var _ TransferBackend = (*LocalBackend)(nil)
