package filehistory

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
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

var ArrayIndexError = errors.New("Array Index out of bounds")

type HistoryEntry struct {
	Path       string
	ParentPath string
	Created    time.Time
	IsSnap     bool
	IsBackup   bool
	fi         os.FileInfo
	target     config.TargetConfig
	Hash       string
}

func (he *HistoryEntry) GetSpecialPath() string {
	if he.IsSnap {
		return fmt.Sprintf("snap://%s%s", he.ParentPath, he.Path)
	}
	return fmt.Sprintf("target://%s/%s%s", he.target.Name, he.ParentPath, he.Path)
}

func (he *HistoryEntry) ToStdout() {
	stdio.OutPrintf(
		`
  - Path:       %s
    Full Path:  %s
    IsTarget:   %v
    IsSnapshot: %v
    Created:    %v
    Hash:       %x
`, he.GetSpecialPath(), he.Path, he.IsBackup, he.IsSnap, he.Created, he.Hash)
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

func (h *History) getHistoryFromSnapshots(absPath string) ([]HistoryEntry, error) {
	he := make([]HistoryEntry, 0)

	vol, err := h.cfg.FindVolumeForPath(absPath)
	if vol == nil || err != nil {
		return nil, err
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

func (h *History) getHistoryFromTarget(absPath string) (he []HistoryEntry, err error) {
	he = make([]HistoryEntry, 0)
	calls := btrfs.TransferCallbacks{}

	vol, _ := h.cfg.FindVolumeForPath(absPath)
	for _, target := range h.cfg.Targets {
		if !slices.Contains(vol.TargetNames, target.Name) {
			continue
		}

		vcfg := vol.GetVolumeConfig()
		var ctx context.Context = context.Background()

		backend, err := btrfs.NewTransferBackend(target, vcfg, stdio.GetStdout(), stdio.GetStderr(), ctx, calls, false)
		if err != nil {
			stdio.ErrPrintf("getHistoryFromTarget(%s): %v\n", absPath, err)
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

	snaps, err := h.getHistoryFromSnapshots(absPath)
	if err == nil {
		stdio.OutPrintf("GetHistoryFromSnapshots(): %v\n", snaps)
		he = append(he, snaps...)
	} else {
		return
	}

	snaps, err = h.getHistoryFromTarget(absPath)
	if err == nil {
		stdio.OutPrintf("GetHistoryFromTarget(): %v\n", snaps)
		he = append(he, snaps...)
	} else {
		return
	}

	return
}

func (h *History) ListSnapshots(volumeName string, targetName string) error {
	ctx := context.Background()
	calls := btrfs.TransferCallbacks{}

	for _, vol := range h.cfg.Volumes {
		if volumeName != "" && !vol.Is(volumeName) {
			continue
		}
		targets, targetsFound := h.cfg.GetTargets(vol.TargetNames)
		if !targetsFound {
			continue
		}
		snaps, err := btrfs.LsSnapshotsFiltered(vol.SnapshotDir, vol.GetPrefix())
		if err != nil {
			return err
		}

		stdio.OutPrintf("\nFound these Snapshots for volume %s:\n", vol.GetPrefix())
		slen := len(snaps) - 1

		for i := slen - 1; i >= 0; i-- {
			idx := int(math.Abs(float64(i - slen)))
			stdio.OutPrintf("S   [%d]: %s\n", i, snaps[idx])
		}
		for _, target := range targets {
			stdio.OutPrintf("Found these Snapshots on target %s:\n", target.Name)
			backend, err := btrfs.NewTransferBackend(target, vol.GetVolumeConfig(), stdio.GetStdout(), stdio.GetStderr(), ctx, calls, false)
			if err != nil {
				return nil
			}
			tSnaps, err := backend.GetSnapshotsFiltered(vol.GetPrefix())
			tslen := len(tSnaps) - 1

			for i := tslen - 1; i >= 0; i-- {
				idx := int(math.Abs(float64(i - tslen)))
				stdio.OutPrintf("T   [%d]: %s\n", i, tSnaps[idx])
			}
		}
	}
	return nil
}

func (h *History) GetDeletedFiles(volume string, goDown int, exclude []string) (he []HistoryEntry, err error) {
	return h.GetDeletedFromSnaps(volume, goDown, exclude)
}

/*
Get all the files that were deleted in volume between the lates snapshot - goDown & its parent
*/
func (h *History) GetDeletedFromSnaps(volume string, goDown int, exclude []string) (he []HistoryEntry, err error) {
	he = make([]HistoryEntry, 0, 10)
	err = nil

	vol, err := h.cfg.GetVolumeFromName(volume)
	if err != nil {
		return
	}
	prefix := vol.GetPrefix()
	snaps, err := btrfs.LsSnapshotsFiltered(vol.SnapshotDir, prefix)
	snaps_len := len(snaps) - 1

	if goDown >= snaps_len-1 {
		err = fmt.Errorf("%w, %d is higher than max %d", ArrayIndexError, goDown, snaps_len-2)
		return
	}

	goDown = snaps_len - goDown
	cSnap := path.Join(vol.SnapshotDir, snaps[goDown])
	pSnap := path.Join(vol.SnapshotDir, snaps[goDown-1])
	stdio.OutPrintf("Found Snapshots: %v\n Selected Parent: %s\n Selected Child: %s\n", snaps, pSnap, cSnap)

	ts, _ := retention.ParseSnapshotTimestamp(cSnap)

	ctx := context.Background()

	sc := btrfs.NewCounter(stdio.GetStdout(), stdio.GetStderr(), false, ctx)
	sc.Start(pSnap, cSnap, nil)
	deleted, err := sc.GetDeletedFiles(func(Path string, lastProgress *time.Time, start time.Time, found uint64) {
		stdio.OutPrintf("\r\033[K%d / ?: Running since %v, Found \"%s\".", found, time.Since(start), Path)
		*lastProgress = time.Now()
	})

	if err != nil {
		return
	}

	for _, entry := range deleted {
		if slices.ContainsFunc(exclude, func(s string) bool {
			return strings.Contains(entry, s)
		}) {
			continue
		}
		he = append(he, HistoryEntry{
			Path:       entry,
			ParentPath: pSnap + "/",
			Created:    ts,
			IsSnap:     true,
			IsBackup:   false,
			fi:         nil,
		})
	}
	return
}

func (h *History) GetDeletedFromTargets(volume string, goDown int) (he []HistoryEntry, err error) {

	/*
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
				stdio.ErrPrintf("GetDeletedFiles: %v\n", err)
				continue
			}

			entries, err := backend.GetDeleted(pSnap, cSnap)
			if err != nil {
				stdio.ErrPrintf("GetDeletedFiles: %v\n", err)
				continue
			}
			for _, entry := range entries {
				he = append(he, HistoryEntry{
					Path:     entry.FullPath,
					Created:  entry.SnapTime,
					IsSnap:   false,
					IsBackup: true,
					fi:       nil,
					target:   target,
				})
			}

		}
	*/
	return nil, errors.New("Not implemented ")
}
