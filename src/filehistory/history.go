package filehistory

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/retention"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

type HistoryEntry struct {
	Path     string
	Created  time.Time
	IsSnap   bool
	IsBackup bool
	fi       os.FileInfo
	target   config.TargetConfig
	Hash     string
}

func (he *HistoryEntry) GetSpecialPath() string {
	if he.IsSnap {
		return fmt.Sprintf("snap://%s", he.Path)
	}
	return fmt.Sprintf("target://%s/%s", he.target.Name, he.Path)
}

type History struct {
	cfg    *config.Config
	doHash bool
}

func NewHistory(cfg *config.Config, enable_hashing bool) *History {
	return &History{
		cfg:    cfg,
		doHash: enable_hashing,
	}
}

func (h *History) GetHistoryFromSnapshots(absPath string) ([]HistoryEntry, error) {
	he := make([]HistoryEntry, 0)

	vol := h.cfg.FindVolumeForPath(absPath)
	if vol == nil {
		return nil, fmt.Errorf("Volume for %s not found!", absPath)
	}
	prefix := vol.GetPrefix()

	snaps, err := btrfs.LsSnapshotsFiltered(vol.SnapshotDir, prefix)
	stdio.OutPrintf("Found %v snaps for given %s path\n", snaps, absPath)

	rel_path := strings.Replace(absPath, vol.SubvolPath, "", 1)
	stdio.OutPrintf("The Relative path is: %s\n", rel_path)

	for _, snap := range snaps {
		newAbsPath := path.Join(vol.SnapshotDir, snap, rel_path)
		ts, ts_found := retention.ParseSnapshotTimestamp(snap)
		stdio.OutPrintf("Checking %s with time %v\n", newAbsPath, ts)

		fi, err := os.Lstat(newAbsPath)
		if err != nil || !ts_found {
			stdio.ErrPrintf("Stat File %s failed %v\nTimestamp parsed %v\n", newAbsPath, err, ts)
			continue
		}

		heehee := HistoryEntry{
			Path:     newAbsPath,
			Created:  ts,
			IsSnap:   true,
			IsBackup: false,
			fi:       fi,
		}

		if h.doHash {
			f, err := os.Open(newAbsPath)
			if err != nil {
				stdio.ErrPrintf("Opening file for hashing failed: %v", err)
			} else {
				defer f.Close()
				hasher := sha256.New()
				if _, err := io.Copy(hasher, f); err != nil {
					stdio.ErrPrintf("Error hashing: %v", err)
				} else {
					heehee.Hash = fmt.Sprintf("%x", hasher.Sum(nil))
				}
			}
		}

		he = append(he, heehee)
	}
	return he, err
}

func (h *History) GetHistoryFromTarget(absPath string) (he []HistoryEntry, err error) {
	he = make([]HistoryEntry, 0)
	calls := btrfs.TransferCallbacks{}

	vol := h.cfg.FindVolumeForPath(absPath)
	for _, target := range h.cfg.Targets {
		if !slices.Contains(vol.TargetNames, target.Name) {
			continue
		}

		vcfg := config.VolumeConfig{
			CompressStream:   vol.CompressStream,
			CacheSizeDiff:    vol.CacheSizeDiff,
			ExclusiveTargets: false,
			RetainTarget:     vol.RetainTarget,
			RetainTargetMin:  vol.RetainTargetMin,
			Prefix:           vol.GetPrefix(),
			VolumePath:       vol.SubvolPath,
		}
		var ctx context.Context = context.Background()

		backend, err := btrfs.NewTransferBackend(target, vcfg, stdio.GetStdout(), stdio.GetStderr(), ctx, calls, false)
		if err != nil {
			stdio.ErrPrintf("GetHistoryFromTarget: %v\n", err)
			continue
		}
		rel_path := strings.Replace(absPath, vol.SubvolPath, "", 1)
		stdio.OutPrintf("The Relative path is: %s\n", rel_path)

		snaps, err := backend.GetFileHistories(target.Path, vcfg.Prefix, rel_path)
		if err != nil {
			return he, err
		}
		for _, snap := range snaps {
			he = append(he, HistoryEntry{
				Path:     snap.FullPath,
				Created:  snap.SnapTime,
				IsSnap:   false,
				IsBackup: true,
				fi:       nil,
				target:   target,
			})
		}
	}
	return
}

func (h *History) GetAllHistoryForFile(absPath string) (he []HistoryEntry, err error) {
	he = make([]HistoryEntry, 0)
	err = nil

	snaps, err := h.GetHistoryFromSnapshots(absPath)
	if err == nil {
		stdio.OutPrintf("GetHistoryFromSnapshots(): %v\n", snaps)
		he = append(he, snaps...)
	} else {
		return
	}

	snaps, err = h.GetHistoryFromTarget(absPath)
	if err == nil {
		stdio.OutPrintf("GetHistoryFromTarget(): %v\n", snaps)
		he = append(he, snaps...)
	} else {
		return
	}

	return
}
