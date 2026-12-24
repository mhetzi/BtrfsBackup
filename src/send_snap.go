package main

import (
	"context"
	"errors"
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/config"
	"path/filepath"
	"slices"
	"time"
)

var Btrfs_send_progress_callbacks = make([]btrfs.SendProgressCallback, 0, 2)
var sendProgressLineOpen bool

type SnapshotSender struct {
	volume    config.Volume
	snapshots []btrfs.SnapshotEntry
	target    config.TargetConfig
	backend   btrfs.TransferBackend
}

func NewSnapshotSender(volume config.Volume, snapshots []btrfs.SnapshotEntry, target config.TargetConfig, exclusiveTargets bool, ctx context.Context, tryLock bool) (*SnapshotSender, error) {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()
	backend, err := btrfs.NewTransferBackend(
		target,
		config.VolumeConfig{
			CompressStream:   volume.CompressStream,
			CacheSizeDiff:    volume.CacheSizeDiff,
			ExclusiveTargets: exclusiveTargets,
			RetainTarget:     volume.RetainTarget,
			RetainTargetMin:  volume.RetainTargetMin,
			Prefix:           volume.GetPrefix(),
			VolumePath:       volume.SubvolPath,
		},
		stdout,
		stderr,
		ctx,
		btrfs.TransferCallbacks{Progress: Btrfs_send_progress_callbacks},
		tryLock,
	)
	if err != nil {
		return nil, err
	}
	return &SnapshotSender{
		volume:    volume,
		snapshots: snapshots,
		target:    target,
		backend:   backend,
	}, nil
}

func (ss *SnapshotSender) CheckVersion() (uint32, error) {
	ver, err := ss.backend.GetVersion()
	if err != nil {
		return 0, fmt.Errorf("get backend version: %w", err)
	}
	if ver != btrfs.PROTO_VER {
		return ver, fmt.Errorf("unsupported backend protocol version %d", ver)
	}
	return ver, nil
}

func (ss *SnapshotSender) Close() error {
	return ss.backend.EndSession()
}

func (ss *SnapshotSender) SendSnapshot(index int) error {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()
	if index < 0 || index >= len(ss.snapshots) {
		return fmt.Errorf("snapshot index %d out of range", index)
	}
	snapshot := ss.snapshots[index].Path
	if snapshot == "" || !filepath.IsAbs(snapshot) {
		return fmt.Errorf("invalid snapshot path %q", snapshot)
	}

	parent := ""
	if index > 0 {
		parent = ss.snapshots[index-1].Path
	}

	fmt.Fprintf(stdout, "Found Parent %s for Snapshot %s\n", parent, snapshot)
	err := ss.sendSnapshotWithParent(snapshot, parent)
	if parent != "" && isMissingReceiveParent(err) {
		fmt.Fprintf(stderr, "Receive parent %q is missing; retrying full snapshot\n", filepath.Base(parent))
		return ss.sendSnapshotWithParent(snapshot, "")
	}
	return err
}

func (ss *SnapshotSender) sendSnapshotWithParent(snapshot, parent string) error {
	stderr := stdio.GetStderr()

	defer finishSendProgress()

	updateSnapshotName(fmt.Sprintf("Sending snapshot %s to target %s", filepath.Base(snapshot), ss.target.Name))

	var incrementalSize uint64
	if ss.volume.CacheSizeDiff {
		size, err := btrfs.LoadCachedSnapshotSize(snapshot)
		if err != nil {
			fmt.Fprintf(stderr, "Subvolume size for %s not found!\n", snapshot)
		} else {
			incrementalSize = size
		}
	}
	return ss.backend.TransferSnapshot(btrfs.SnapshotTransfer{
		Snapshot:         snapshot,
		Parent:           parent,
		IncerementalSize: incrementalSize,
	})
}

func (ss *SnapshotSender) TargetSnapshotExists(snapshotName string, lsCache *[]string) (bool, error) {
	if snapshotName == "" || filepath.Base(snapshotName) != snapshotName {
		return false, fmt.Errorf("invalid target snapshot name %q", snapshotName)
	}
	if lsCache == nil {
		return false, fmt.Errorf("target snapshot cache is nil")
	}
	if *lsCache == nil {
		snapshots, err := ss.backend.GetSnapshots()
		if err != nil {
			return false, err
		}
		*lsCache = snapshots
	}
	return slices.Contains(*lsCache, snapshotName), nil
}

func isMissingReceiveParent(err error) bool {
	return errors.Is(err, btrfs.ErrReceiveParentMissing)
}

func isExistingReceiveSnapshot(err error) bool {
	return errors.Is(err, btrfs.ErrReceiveSnapshotExists)
}

func printProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int, prepend string) {
	stderr := stdio.GetStderr()
	message, ok := progressMessage(sent, total, elapsed, buff_unread, buff_size, prepend)
	if !ok {
		return
	}
	fmt.Fprintf(stderr, "%s\n", message)
}

func progressMessage(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int, prepend string) (string, bool) {
	if elapsed <= 0 {
		return "", false
	}
	percent := 0.0
	if total > 0 {
		percent = float64(sent) * 100 / float64(total)
	}
	speed := uint64(float64(sent) / elapsed.Seconds())
	return fmt.Sprintf(
		"%s: %s / %s (%3.2f%%), speed %s/s Buff[%s | %s]",
		prepend,
		btrfs.FormatBytes(sent),
		btrfs.FormatBytes(total),
		percent,
		btrfs.FormatBytes(speed),
		btrfs.FormatBytes(uint64(buff_unread)),
		btrfs.FormatBytes(uint64(buff_size)),
	), true
}

func printSendProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	if (tuiAppState != nil && !tuiAppState.IsStopped()) || unixState != nil {
		return
	}
	message, ok := progressMessage(sent, total, elapsed, buff_unread, buff_size, "Send progress")
	if !ok {
		return
	}
	stderr := stdio.GetStderr()
	fmt.Fprintf(stderr, "\r\033[K%s", message)
	sendProgressLineOpen = true
}

func finishSendProgress() {
	if sendProgressLineOpen {
		stderr := stdio.GetStderr()
		fmt.Fprintln(stderr)
		sendProgressLineOpen = false
	}
}

func callProgressCallbacks(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	for _, callback := range Btrfs_send_progress_callbacks {
		callback(sent, total, elapsed, buff_unread, buff_size)
	}
}
