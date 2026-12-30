package main

import (
	"context"
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/retention"
	"mhetzi/btrfsBackup/utils"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

/* Returns subvolume that was snapshoted, the snapshot of subvolume */
func createSnapshot(volume config.Volume, label string) (subvolume string, snapshot string, err error) {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()
	subvolume = filepath.Clean(volume.SubvolPath)
	snapshotDir := filepath.Clean(volume.SnapshotDir)
	if subvolume == "." || subvolume == "" {
		return "", "", fmt.Errorf("subvolume path is empty")
	}
	if label != "" {
		if err := config.ValidateSnapshotLabel(label); err != nil {
			return "", "", err
		}
	}
	if snapshotDir == "." || snapshotDir == "" {
		return "", "", fmt.Errorf("snapshot directory is empty")
	}
	if !filepath.IsAbs(subvolume) || !filepath.IsAbs(snapshotDir) {
		return "", "", fmt.Errorf("subvolume and snapshot directory must be absolute paths")
	}
	if err := os.MkdirAll(snapshotDir, 0755); err != nil {
		return "", "", fmt.Errorf("create snapshot directory %q: %w", snapshotDir, err)
	}

	snapshot = filepath.Join(snapshotDir, fmt.Sprintf("%s.%s", filepath.Base(subvolume), retention.SnapshotName(time.Now(), label)))
	command := exec.Command("btrfs", "subvolume", "snapshot", "-r", subvolume, snapshot)
	fmt.Fprintf(stdout, "Creating Snapshot running: %v. \n", command.Args)
	command.Stderr = stderr
	if err := command.Run(); err != nil {
		return "", "", fmt.Errorf("create snapshot %q: %w", snapshot, err)
	}
	return subvolume, snapshot, nil
}

func cacheSnapshotSizeDiff(volume config.Volume, snapshot string, hostSpawn bool, force_cache bool, ctx context.Context) error {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()
	parent, err := btrfs.LatestSnapshotFromDir(volume.SnapshotDir, snapshot, filepath.Base(volume.SubvolPath))
	if err != nil {
		return err
	}
	if parent == "" && !force_cache {
		fmt.Println("SizeCache: No Parent!")
		return nil
	}

	counter := btrfs.NewCounter(stdout, stderr, hostSpawn, ctx)
	counter.Start(parent, snapshot, nil)
	defer counter.Wait()

	if updateSnapshotName(fmt.Sprintf("Generating Size Diff for :%s", volume.SubvolPath)) {
		if tuiAppState != nil {
			counter.SetPrinter(tuiAppState.TuiCountProgressPrinter)
		} else if unixState != nil {
			counter.SetPrinter(unixState.TuiCountProgressPrinter)
		}
	}

	diff, parseErr := counter.CountChangedBytes()
	if parseErr != nil {
		counter.Abort()
		return fmt.Errorf("parse btrfs diff: %w", parseErr)
	}
	if err := counter.Wait(); err != nil {
		return fmt.Errorf("btrfs diff: %w", err)
	}
	cachePath := snapshot + ".size"
	if err := os.WriteFile(cachePath, []byte(utils.FormatBytes(diff)+"\n"), 0644); err != nil {
		return fmt.Errorf("write snapshot size %q: %w", cachePath, err)
	}
	return nil
}
