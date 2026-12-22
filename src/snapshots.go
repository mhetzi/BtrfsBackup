package main

import (
	"context"
	"fmt"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/config"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

/* Returns subvolume that was snapshoted, the snapshot of subvolume */
func createSnapshot(volume config.Volume, label string) (subvolume string, snapshot string, err error) {
	subvolume = filepath.Clean(volume.SubvolPath)
	snapshotDir := filepath.Clean(volume.SnapshotDir)
	if subvolume == "." || subvolume == "" {
		return "", "", fmt.Errorf("subvolume path is empty")
	}
	if label != "" {
		if err := validateSnapshotLabel(label); err != nil {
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

	snapshot = filepath.Join(snapshotDir, fmt.Sprintf("%s.%s", filepath.Base(subvolume), snapshotName(time.Now(), label)))
	command := exec.Command("btrfs", "subvolume", "snapshot", "-r", subvolume, snapshot)
	fmt.Fprintf(stdout, "Creating Snapshot running: %v. \n", command.Args)
	command.Stderr = stderr
	if err := command.Run(); err != nil {
		return "", "", fmt.Errorf("create snapshot %q: %w", snapshot, err)
	}
	return subvolume, snapshot, nil
}

func validateSnapshotLabel(label string) error {
	if label == "" {
		return fmt.Errorf("snapshot label must not be empty")
	}
	if label == "." || label == ".." || strings.HasPrefix(label, ".") || strings.HasSuffix(label, ".") ||
		strings.IndexFunc(label, func(character rune) bool {
			return !unicode.IsLetter(character) &&
				!unicode.IsDigit(character) &&
				character != '.' &&
				character != '-' &&
				character != '_'
		}) >= 0 {
		return fmt.Errorf("invalid snapshot label %q: use letters, digits, dots, hyphens, and underscores", label)
	}
	return nil
}

func cacheSnapshotSizeDiff(volume config.Volume, snapshot string, hostSpawn bool, force_cache bool, ctx context.Context) error {
	parent, err := latestSnapshot(volume.SnapshotDir, snapshot, filepath.Base(volume.SubvolPath))
	args := []string{}
	if err != nil {
		return err
	}
	if parent == "" && !force_cache {
		fmt.Println("SizeCache: No Parent!")
		return nil
	} else if parent != "" {
		args = append(args, "-p", parent)
	}
	args = append(args, snapshot)

	counter := btrfs.NewCounter(stdout, stderr, hostSpawn, ctx)

	command, err := counter.BtrfsSendCommand(args)
	if err != nil {
		return fmt.Errorf("create btrfs send command: %w", err)
	}
	fmt.Fprintf(stdout, "Creating Size cache running: %v. \n", command.Args)
	if updateSnapshotName(fmt.Sprintf("Generating Size Diff for :%s", volume.SubvolPath)) {
		if tuiAppState != nil {
			counter.SetPrinter(tuiAppState.TuiCountProgressPrinter)
		} else if unixState != nil {
			counter.SetPrinter(unixState.TuiCountProgressPrinter)
		}
	}
	command.Stderr = stderr

	if err := command.Start(); err != nil {
		return fmt.Errorf("start btrfs diff: %w", err)
	}
	diff, parseErr := counter.CountChangedBytes()
	if parseErr != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		return fmt.Errorf("parse btrfs diff: %w", parseErr)
	}
	if err := command.Wait(); err != nil {
		return fmt.Errorf("btrfs diff: %w", err)
	}
	cachePath := snapshot + ".size"
	if err := os.WriteFile(cachePath, []byte(btrfs.FormatBytes(diff)+"\n"), 0644); err != nil {
		return fmt.Errorf("write snapshot size %q: %w", cachePath, err)
	}
	return nil
}

func latestSnapshot(snapshotDir, exclude string, snapshotPrefix ...string) (string, error) {
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return "", fmt.Errorf("read snapshot directory %q: %w", snapshotDir, err)
	}
	var latest btrfs.SnapshotEntry
	for _, entry := range entries {
		path := filepath.Join(snapshotDir, entry.Name())
		if !entry.IsDir() || path == exclude {
			continue
		}
		created, ok := parseSnapshotName(entry.Name(), snapshotPrefix...)
		if !ok || (latest.Path != "" && !created.After(latest.Created)) {
			continue
		}
		latest = btrfs.SnapshotEntry{Path: path, Created: created}
	}
	return latest.Path, nil
}

func volumeSnapshots(volume config.Volume) ([]btrfs.SnapshotEntry, error) {
	entries, err := os.ReadDir(volume.SnapshotDir)
	if err != nil {
		return nil, fmt.Errorf("read snapshot directory %q: %w", volume.SnapshotDir, err)
	}
	snapshots := make([]btrfs.SnapshotEntry, 0, len(entries))
	prefix := filepath.Base(volume.SubvolPath)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		created, ok := parseSnapshotName(entry.Name(), prefix)
		if ok {
			snapshots = append(snapshots, btrfs.SnapshotEntry{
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

func cleanOldSnaps(volume config.Volume) error {
	if volume.RetainSnaps == "" {
		return nil
	}
	rules, err := parseRetention(volume.RetainSnaps)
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
	snapshots := make([]btrfs.SnapshotEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		created, ok := parseSnapshotName(entry.Name(), filepath.Base(volume.SubvolPath))
		if !ok {
			continue
		}
		snapshots = append(snapshots, btrfs.SnapshotEntry{
			Path:    filepath.Join(volume.SnapshotDir, entry.Name()),
			Created: created,
		})
	}
	minimumAge, err := parseMinimumAge(volume.RetainSnapsMin)
	if err != nil {
		return fmt.Errorf("parse minimum snapshot age: %w", err)
	}
	pathsToDelete := snapshotsToDelete(snapshots, rules, now, minimumAge)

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
		if err := removeSnapshotSizeCache(path); err != nil {
			return err
		}
	}
	return nil
}

func parseMinimumAge(value config.RetainString) (time.Duration, error) {
	if value == "" {
		return 0, nil
	}
	fields := strings.Fields(string(value))
	if len(fields) != 1 {
		return 0, fmt.Errorf("expected one duration, got %q", value)
	}
	if len(fields[0]) < 2 {
		return 0, fmt.Errorf("invalid duration %q", value)
	}
	count, err := strconv.ParseInt(fields[0][:len(fields[0])-1], 10, 64)
	if err != nil || count < 0 {
		return 0, fmt.Errorf("invalid duration %q", value)
	}
	unit := fields[0][len(fields[0])-1]
	var multiplier time.Duration
	switch unit {
	case 'h':
		multiplier = time.Hour
	case 'd':
		multiplier = 24 * time.Hour
	case 'w':
		multiplier = 7 * 24 * time.Hour
	case 'm':
		multiplier = 31 * 24 * time.Hour
	case 'y':
		multiplier = 365 * 24 * time.Hour
	default:
		return 0, fmt.Errorf("invalid duration unit in %q", value)
	}
	if count > int64((time.Duration(1<<63-1))/multiplier) {
		return 0, fmt.Errorf("duration overflows time.Duration")
	}
	return time.Duration(count) * multiplier, nil
}

func removeSnapshotSizeCache(snapshot string) error {
	cachePath := snapshot + ".size"
	if err := os.Remove(cachePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete snapshot size cache %q: %w", cachePath, err)
	}
	return nil
}

func cleanTargetSnapshots(targetPath string, retain config.RetainString, minimum config.RetainString, hostSpawn bool) (deleted []string, err error) {
	rules, err := parseRetention(retain)
	if err != nil {
		return nil, fmt.Errorf("parse target retention: %w", err)
	}
	minimumAge, err := parseMinimumAge(minimum)
	if err != nil {
		return nil, fmt.Errorf("parse minimum target age: %w", err)
	}
	entries, err := os.ReadDir(targetPath)
	if err != nil {
		return nil, fmt.Errorf("read target snapshot directory %q: %w", targetPath, err)
	}
	snapshots := make([]btrfs.SnapshotEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		created, ok := parseSnapshotName(entry.Name())
		if ok {
			snapshots = append(snapshots, btrfs.SnapshotEntry{
				Path:    filepath.Join(targetPath, entry.Name()),
				Created: created,
			})
		}
	}
	todo := snapshotsToDelete(snapshots, rules, time.Now(), minimumAge)
	for _, path := range todo {
		var command *exec.Cmd
		if hostSpawn {
			command = exec.Command("host-spawn", "-no-pty", "btrfs", "subvolume", "delete", path)
		} else {
			command = exec.Command("btrfs", "subvolume", "delete", path)
		}
		command.Stderr = stderr
		if err := command.Run(); err != nil {
			return nil, fmt.Errorf("delete target snapshot %q: %w\n", path, err)
		}
	}
	return todo, nil
}

type retentionRule struct {
	count int
	unit  byte
}

func parseRetention(value config.RetainString) (map[byte]int, error) {
	rules := make(map[byte]int)
	for token := range strings.FieldsSeq(string(value)) {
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
			return nil, fmt.Errorf("duplicate retention unit %q", unit)
		}
		rules[unit] = count
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("retention rules are empty")
	}
	return rules, nil
}

func parseSnapshotName(name string, snapshotPrefix ...string) (time.Time, bool) {
	if len(snapshotPrefix) > 0 {
		prefix := snapshotPrefix[0] + "."
		if !strings.HasPrefix(name, prefix) {
			return time.Time{}, false
		}
		name = strings.TrimPrefix(name, prefix)
	}
	return btrfs.ParseSnapshotTimestamp(name)
}

func snapshotsToDelete(snapshots []btrfs.SnapshotEntry, rules map[byte]int, now time.Time, minimumAge ...time.Duration) []string {
	sort.Slice(snapshots, func(left, right int) bool {
		return snapshots[left].Created.After(snapshots[right].Created)
	})
	kept := make(map[byte]int)
	var paths []string
	for _, snapshot := range snapshots {
		fmt.Fprintf(stderr, "Testing %s for cleanup\n", snapshot.Path)
		if len(minimumAge) > 0 && now.Sub(snapshot.Created) < minimumAge[0] {
			continue
		}
		unit := snapshotAgeUnit(now.Sub(snapshot.Created))
		limit, configured := rules[unit]
		if !configured {
			limit = 1
		}
		fmt.Fprintf(stderr, "configured: %v unit: %v count: %d limit %d\n", !configured, unit, kept[unit], limit)
		if kept[unit] < limit {
			kept[unit]++
			continue
		}
		fmt.Fprintf(stderr, "Snapshot %s outside of Rules. Add to cleanlist...\n", snapshot.Path)
		paths = append(paths, snapshot.Path)
	}
	fmt.Fprintf(stderr, "Rules %v | Kept: %v\n", rules, kept)
	return paths
}

func snapshotAgeUnit(age time.Duration) byte {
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

func snapshotName(now time.Time, label string) string {
	name := now.Format("2006-01-02T15:04:05-070000")
	if label != "" {
		name += "." + label
	}
	return name
}
