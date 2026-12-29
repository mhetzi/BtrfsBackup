package btrfs

import (
	"bufio"
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/report"
	"mhetzi/btrfsBackup/retention"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

type SubvolumeInfo struct {
	RootLine       string
	Name           string
	UUID           string
	ParentUUID     string
	ReceivedUUID   string
	CreationTime   *time.Time
	SubvolumeID    int64
	Generation     int64
	GenAtCreation  int64
	ParentID       int64
	TopLevelID     int64
	Flags          string
	SendTransID    int64
	SendTime       *time.Time
	ReceiveTransID int64
	ReceiveTime    *time.Time
	Snapshots      []string
	QuotaGroup     string
}

var (
	reKeyValue = regexp.MustCompile(`^\s*([^:]+):\s*(.*)$`)
	timeLayout = "2006-01-02 15:04:05 -0700"
)

func ParseBtrfsSubvolumeShow(output string) (*SubvolumeInfo, error) {
	info := &SubvolumeInfo{}

	scanner := bufio.NewScanner(strings.NewReader(output))
	inSnapshots := false

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		// Erste Zeile: Pfad / Name des Subvolumes
		if info.RootLine == "" && !strings.Contains(line, ":") {
			info.RootLine = trimmed
			continue
		}

		m := reKeyValue.FindStringSubmatch(line)
		if len(m) != 3 {
			// Snapshot-Unterzeilen ohne ":"
			if inSnapshots {
				info.Snapshots = append(info.Snapshots, strings.TrimSpace(line))
			}
			continue
		}

		key := strings.TrimSpace(m[1])
		val := strings.TrimSpace(m[2])

		switch key {
		case "Name":
			info.Name = val
			inSnapshots = false
		case "UUID":
			info.UUID = val
		case "Parent UUID":
			info.ParentUUID = val
		case "Received UUID":
			info.ReceivedUUID = val
		case "Creation time":
			t, err := parseTimePtr(val)
			if err != nil {
				return nil, fmt.Errorf("creation time: %w", err)
			}
			info.CreationTime = t
		case "Subvolume ID":
			info.SubvolumeID = parseInt64(val)
		case "Generation":
			info.Generation = parseInt64(val)
		case "Gen at creation":
			info.GenAtCreation = parseInt64(val)
		case "Parent ID":
			info.ParentID = parseInt64(val)
		case "Top level ID":
			info.TopLevelID = parseInt64(val)
		case "Flags":
			info.Flags = val
		case "Send transid":
			info.SendTransID = parseInt64(val)
		case "Send time":
			t, err := parseTimePtr(val)
			if err != nil {
				return nil, fmt.Errorf("send time: %w", err)
			}
			info.SendTime = t
		case "Receive transid":
			info.ReceiveTransID = parseInt64(val)
		case "Receive time":
			t, err := parseTimePtr(val)
			if err != nil {
				return nil, fmt.Errorf("receive time: %w", err)
			}
			info.ReceiveTime = t
		case "Snapshot(s)":
			inSnapshots = true
		case "Quota group":
			inSnapshots = false
			info.QuotaGroup = val
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return info, nil
}

func getSubvolumeInfos(targetPath string) (infos []*SubvolumeInfo, err error) {
	infos = make([]*SubvolumeInfo, 0)
	err = nil

	ls, err := LsSnapshots(targetPath)
	if err != nil {
		err = fmt.Errorf("lsSnapshots: %w", err)
		return
	}
	infos = make([]*SubvolumeInfo, 0, len(ls))
	for _, name := range ls {
		cmd := exec.Command("btrfs", "subvolume", "show", targetPath+"/"+name)
		output, err := cmd.Output()
		if err != nil {
			continue
		}
		info, err := ParseBtrfsSubvolumeShow(string(output))
		if err != nil {
			return nil, fmt.Errorf("parse btrfs subvolume show output for %s: %w", targetPath+"/"+name, err)
		}
		infos = append(infos, info)
	}

	return
}

func LsSnapshots(path string) (entries []string, err error) {
	var osent []os.DirEntry
	entries = make([]string, 0)
	err = nil

	osent, err = os.ReadDir(path)
	if err != nil {
		return
	}

	for _, ent := range osent {
		if ent.IsDir() {
			entries = append(entries, ent.Name())
		}
	}
	return
}

func LsSnapshotsFiltered(p string, prefix string) (entries []string, err error) {
	var osent []os.DirEntry
	entries = make([]string, 0)
	err = nil

	osent, err = os.ReadDir(p)
	if err != nil {
		return
	}

	for _, ent := range osent {
		base := path.Base(ent.Name())
		if ent.IsDir() && strings.HasPrefix(base, prefix) {
			entries = append(entries, ent.Name())
		}
	}
	return
}

func GetIncompleteSnapshots(targetPath string) (paths []string, err error) {
	paths = make([]string, 0)
	err = nil

	infos, err := getSubvolumeInfos(targetPath)
	if err != nil {
		return nil, fmt.Errorf("get subvolume infos: %w from %s", err, targetPath)
	}
	for _, info := range infos {
		if info.ReceivedUUID == "" || info.ReceivedUUID == "-" || !strings.Contains(info.Flags, "readonly") {
			real_path := path.Join(targetPath, info.Name)
			paths = append(paths, real_path)
			stdio.OutPrintf("Incomplete snapshot found: %s\n", real_path)
			stdio.OutPrintf("btrfsinfo: %v\n\n", info)
		}
	}
	return
}

func CleanTargetSnapshots(targetPath string, retain config.RetainString, minimum config.RetainString, hostSpawn bool, prefix string, keep string) (deleted []string, err error) {
	rules, err := retention.ParseRetention(retain)
	if err != nil {
		return nil, fmt.Errorf("parse target retention: %w", err)
	}
	minimumAge, err := retention.ParseMinimumAge(minimum)
	if err != nil {
		return nil, fmt.Errorf("parse minimum target age: %w", err)
	}
	entries, err := os.ReadDir(targetPath)
	if err != nil {
		return nil, fmt.Errorf("read target snapshot directory %q: %w", targetPath, err)
	}
	snapshots := make([]SnapshotEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if entry.Name() == path.Base(keep) {
			stdout := stdio.GetStdout()
			fmt.Fprintf(stdout, "CleanTargetSnapshots(): ignoring \"%s\".", keep)
			continue
		}
		created, ok := retention.ParseSnapshotName(entry.Name(), prefix)
		if ok {
			snapshots = append(snapshots, SnapshotEntry{
				Path:    filepath.Join(targetPath, entry.Name()),
				Created: created,
			})
		}
	}
	todo := SnapshotsToDelete(snapshots, rules, time.Now(), minimumAge)
	err = DeleteSnapshots(hostSpawn, todo)
	return todo, nil
}

func DeleteSnapshots(hostSpawn bool, snapshots []string) error {
	stderr := stdio.GetStderr()

	if len(snapshots) > 0 {

		var command *exec.Cmd
		if hostSpawn {
			args := append([]string{"host-spawn", "-no-pty", "btrfs", "subvolume", "delete"}, snapshots...)
			command = exec.Command(args[0], args[1:]...)
		} else {
			args := append([]string{"btrfs", "subvolume", "delete"}, snapshots...)
			command = exec.Command(args[0], args[1:]...)
		}
		command.Stderr = stderr
		if err := command.Run(); err != nil {
			return fmt.Errorf("delete snapshot %q: %w\n", snapshots, err)
		}
		return nil
	}
	return nil
}

func CleanOldSnaps(cfg *config.Config, volume config.Volume, updateSnapshotName func(string) bool, end_report *report.Report) error {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()
	fmt.Fprintf(stdout, "CleanOldSnaps(): \n")

	rs, rsm := cfg.GetRetainForVolume(volume)

	rules, err := retention.ParseRetention(rs)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(volume.SnapshotDir)
	if err != nil {
		return fmt.Errorf("read snapshot directory %q: %w", volume.SnapshotDir, err)
	}

	if !updateSnapshotName(fmt.Sprintf("Cleaning Old Snapshots for :%s", volume.SubvolPath)) {
		fmt.Fprintf(stdout, "Cleaning snapshots for: %s\n", volume.SubvolPath)
	}

	now := time.Now()
	snapshots := make([]SnapshotEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		created, ok := retention.ParseSnapshotName(entry.Name(), filepath.Base(volume.SubvolPath))
		if !ok {
			continue
		}
		snapshots = append(snapshots, SnapshotEntry{
			Path:    filepath.Join(volume.SnapshotDir, entry.Name()),
			Created: created,
		})
	}
	minimumAge, err := retention.ParseMinimumAge(rsm)
	if err != nil {
		return fmt.Errorf("parse minimum snapshot age: %w", err)
	}
	pathsToDelete := SnapshotsToDelete(snapshots, rules, now, minimumAge)

	if len(pathsToDelete) > 0 {

		args := []string{"subvolume", "delete", "-c"}
		args = append(args, pathsToDelete...)

		fmt.Fprintf(stdout, "Running cleaner cmd: %v", args)

		command := exec.Command("btrfs", args...)
		command.Stderr = stderr
		if err := command.Run(); err != nil {
			return fmt.Errorf("delete snapshot %q: %w", pathsToDelete, err)
		}
		if end_report != nil {
			end_report.Deleted[volume.SubvolPath] = append(end_report.Deleted[volume.SubvolPath], pathsToDelete...)
		}
	}

	fmt.Fprintf(stdout, "Cleaning %v up.\n", pathsToDelete)

	for _, path := range pathsToDelete {
		if err := RemoveSnapshotSizeCache(path); err != nil {
			return err
		}
	}
	return nil
}

func RemoveSnapshotSizeCache(snapshot string) error {
	cachePath := snapshot + ".size"
	if err := os.Remove(cachePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete snapshot size cache %q: %w", cachePath, err)
	}
	return nil
}

func LatestSnapshotFromStrings(paths []string, exclude string, snapshotPrefix string) string {
	var latest SnapshotEntry

	for _, entry := range paths {
		if entry == exclude {
			continue
		}
		created, ok := retention.ParseSnapshotName(entry, snapshotPrefix)
		if !ok || (latest.Path != "" && !created.After(latest.Created)) {
			continue
		}
		latest = SnapshotEntry{Path: entry, Created: created}
	}
	return latest.Path
}

func SortSnapshotListByNewest(snaps []string, prefix string) (sorted []SnapshotEntry) {

	for _, entry := range snaps {
		created, ok := retention.ParseSnapshotName(entry, prefix)
		if !ok {
			continue
		}
		nse := SnapshotEntry{Path: entry, Created: created}
		sorted = append(sorted, nse)
	}
	slices.SortFunc(sorted, func(a, e SnapshotEntry) int {
		return a.Created.Compare(e.Created)
	})
	slices.Reverse(sorted)
	return
}

func CompareSnapshotEntry(snaps []SnapshotEntry, toSearch SnapshotEntry) (found *SnapshotEntry) {
	for _, snap := range snaps {
		if snap.Created.Compare(toSearch.Created) == 0 {
			return &snap
		}
	}
	return nil
}

func FindCommonLatestSnapshot(snap, target []string, prefix string) *SnapshotEntry {
	sorted_snap := SortSnapshotListByNewest(snap, prefix)
	sorted_target := SortSnapshotListByNewest(target, prefix)

	for _, te := range sorted_target {
		if found := CompareSnapshotEntry(sorted_snap, te); found != nil {
			return found
		}
	}
	return nil
}

func LatestSnapshotFromDir(snapshotDir, exclude string, snapshotPrefix string) (string, error) {
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return "", fmt.Errorf("read snapshot directory %q: %w", snapshotDir, err)
	}
	var latest SnapshotEntry
	for _, entry := range entries {
		path := filepath.Join(snapshotDir, entry.Name())
		if !entry.IsDir() || path == exclude {
			continue
		}
		created, ok := retention.ParseSnapshotName(entry.Name(), snapshotPrefix)
		if !ok || (latest.Path != "" && !created.After(latest.Created)) {
			continue
		}
		latest = SnapshotEntry{Path: path, Created: created}
	}
	return latest.Path, nil
}

func SnapshotsToDelete(snapshots []SnapshotEntry, rules retention.RetentionRule, now time.Time, minimumAge ...time.Duration) []string {
	sort.Slice(snapshots, func(left, right int) bool {
		return snapshots[left].Created.After(snapshots[right].Created)
	})
	kept := make(map[byte]int)
	var paths []string
	r := retention.NewRetention[string](rules)
	for _, snapshot := range snapshots {
		stdio.ErrPrintf("Testing %s for cleanup\n", snapshot.Path)
		//if len(minimumAge) > 0 && now.Sub(snapshot.Created) < minimumAge[0] {
		//	continue
		//}
		//unit := retention.SnapshotAgeUnit(now.Sub(snapshot.Created))
		//limit, configured := rules[unit]
		//if !configured {
		//	limit = 1
		//}
		//stdio.OutPrintf("configured: %v unit: %v count: %d limit %d\n", configured, unit, kept[unit], limit)
		//if kept[unit] < limit {
		//	kept[unit]++
		//	continue
		//}
		if r.AddEntry(snapshot.Created, snapshot.Path) {
			continue
		}
		stdio.ErrPrintf("Snapshot %s outside of Rules. Add to cleanlist...\n", snapshot.Path)
		paths = append(paths, snapshot.Path)
	}
	stdio.ErrPrintf("Rules %v | Kept: %v\n", rules, kept)
	r.PrintRetention()
	return paths
}
func VolumeSnapshots(volume config.Volume) ([]SnapshotEntry, error) {
	entries, err := os.ReadDir(volume.SnapshotDir)
	if err != nil {
		return nil, fmt.Errorf("read snapshot directory %q: %w", volume.SnapshotDir, err)
	}
	snapshots := make([]SnapshotEntry, 0, len(entries))
	prefix := filepath.Base(volume.SubvolPath)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		created, ok := retention.ParseSnapshotName(entry.Name(), prefix)
		if ok {
			snapshots = append(snapshots, SnapshotEntry{
				Path:    filepath.Join(volume.SnapshotDir, entry.Name()),
				Created: created,
			})
		}
	}
	sort.Slice(snapshots, func(left, right int) bool {
		return snapshots[left].Created.Before(snapshots[right].Created)
	})
	return snapshots, nil
}

func parseTimePtr(s string) (*time.Time, error) {
	if s == "-" || s == "n/a" || s == "" {
		return nil, nil
	}
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func parseInt64(s string) int64 {
	var n int64
	fmt.Sscanf(s, "%d", &n)
	return n
}
