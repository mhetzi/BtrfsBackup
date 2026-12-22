package btrfs

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
)

// NewTransferBackend selects the implementation for a configured target.
func NewTransferBackend(
	target TargetConfig,
	volume VolumeConfig,
	stdout, stderr io.Writer,
	ctx context.Context,
	callbacks TransferCallbacks,
	tryLock bool,
) (TransferBackend, error) {
	if target.Path == "" || !filepath.IsAbs(target.Path) {
		return nil, fmt.Errorf("target path %q must be absolute", target.Path)
	}

	switch target.Type {
	case "", TARGET_LOCAL:
		return NewLocalBackend(target, volume, stdout, stderr, ctx, callbacks, tryLock), nil
	case TARGET_SSH:
		return NewSSHBackend(target, volume, &stdout, &stderr, ctx, callbacks)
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
