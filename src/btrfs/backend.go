package btrfs

import (
	"context"
	"fmt"
	"io"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/report"
	"path/filepath"
)

// NewTransferBackend selects the implementation for a configured target.
func NewTransferBackend(
	target config.TargetConfig,
	volume config.VolumeConfig,
	stdout, stderr io.Writer,
	ctx context.Context,
	callbacks TransferCallbacks,
	tryLock bool,
	report *report.Report,
) (TransferBackend, error) {
	if target.Path == "" || !filepath.IsAbs(target.Path) {
		return nil, fmt.Errorf("target path %q must be absolute", target.Path)
	}

	switch target.Type {
	case config.TARGET_LOCAL:
		fmt.Fprintf(stderr, "Creating local backend for target %q at path %q\n", target.Name, target.Path)
		return NewLocalBackend(target, volume, stdout, stderr, ctx, callbacks, tryLock, report), nil
	case config.TARGET_SSH:
		fmt.Fprintf(stderr, "Creating SSH backend for target %q at path %q\n", target.Name, target.Path)
		return NewSSHBackend(target, volume, &stdout, &stderr, ctx, callbacks, report)
	default:
		return nil, fmt.Errorf("unsupported target type %q", target.Type)
	}
}

func validateSnapshotTransfer(snapshot SnapshotTransfer) error {
	if snapshot.Snapshot == "" || !filepath.IsAbs(snapshot.Snapshot) {
		return fmt.Errorf("snapshot path %q must be absolute", snapshot.Snapshot)
	}
	if snapshot.Parent != "" && !filepath.IsAbs(snapshot.Parent) {
		return fmt.Errorf("parent snapshot path %q must be absolute", snapshot.Parent)
	}
	return nil
}
