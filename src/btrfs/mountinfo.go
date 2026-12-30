package btrfs

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/retention"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/KarpelesLab/reflink"
)

func getUuidFromBtrfs(mountPoint string) (string, error) {
	cmd := exec.Command("btrfs", "filesystem", "show", mountPoint)
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("btrfs filesystem show failed: %w", err)
	}

	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "Label:") && strings.Contains(line, "uuid:") {
			parts := strings.Fields(line)
			for i, part := range parts {
				if part == "uuid:" && i+1 < len(parts) {
					return parts[i+1], nil
				}
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("error reading btrfs output: %w", err)
	}

	return "", fmt.Errorf("uuid not found in btrfs output")
}

func UUIDForPath(path string) (string, error) {
	mountPoint, dev, devPath, err := findMountInfo(path)
	if err != nil {
		return "", err
	}

	if mountPoint != "" {
		u, err := getUuidFromBtrfs(mountPoint)
		if err == nil {
			return u, nil
		}
		err = fmt.Errorf("getUuidFromBtrfs(%q) failed: %w\n", mountPoint, err)
	}

	var resolvedDevName string = ""
	tdevPath, err2 := sysDevPath(dev)
	if err != nil {
		err = fmt.Errorf("%w\nsysDevPath(%q) failed: %w", err, mountPoint, err2)
	}
	resolvedDevName, err2 = resolveDevPath(devPath)
	if resolvedDevName == "" {
		return "", fmt.Errorf("%w\nresolveDevPath(%q) failed: %w", err, mountPoint, err2)
	}

	uuid, err := uuidForDevice(tdevPath, resolvedDevName)
	if err != nil {
		return "", fmt.Errorf("uuidForDevice(%q, %q) failed: %w", tdevPath, resolvedDevName, err)
	}

	return uuid, nil
}

func TargetLockPath(path string) (string, error) {
	uuid, err := UUIDForPath(path)
	if err == nil {
		return targetLockPathForIdentity(uuid, ""), nil
	}

	mountPoint, _, _, mountErr := findMountInfo(path)
	if mountErr != nil {
		return "", fmt.Errorf("get target filesystem UUID: %v; find target mountpoint: %w", err, mountErr)
	}
	return targetLockPathForIdentity("", mountPoint), nil
}

func targetLockPathForIdentity(uuid, mountPoint string) string {
	identity := uuid
	if identity == "" {
		hash := sha256.Sum256([]byte(filepath.Clean(mountPoint)))
		identity = "mount-" + hex.EncodeToString(hash[:])
	}
	return filepath.Join(os.TempDir(), "btrfs-backup-"+identity+".lock")
}

func FindMountInfoFromReader(r io.Reader, path string) (mountPoint, dev, devPath string, err error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", "", "", err
	}

	var bestMount, bestDev, bestPath string

	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.Split(line, " - ")
		if len(parts) != 2 {
			continue
		}

		left := strings.Fields(parts[0])
		right := strings.Fields(parts[1])
		if len(left) < 5 {
			continue
		}
		if len(right) < 3 {
			continue
		}

		mount := left[4]
		devID := left[2]
		devPath := right[1]

		if devPath == "tmpfs" || devPath == "proc" || devPath == "sysfs" || devPath == "devpts" {
			continue
		}

		if !strings.HasPrefix(devPath, "/dev/") {
			continue
		}

		if isPrefixPath(absPath, mount) && len(mount) > len(bestMount) {
			bestMount = mount
			bestDev = devID
			bestPath = devPath
		}
	}
	if err := scanner.Err(); err != nil {
		return "", "", "", err
	}
	if bestMount == "" {
		return "", "", "", fmt.Errorf("mountpoint not found for %s", path)
	}

	return bestMount, bestDev, bestPath, nil
}

func findMountInfo(path string) (mountPoint, dev, devPath string, err error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "", "", "", err
	}
	defer f.Close()

	return FindMountInfoFromReader(f, path)
}

func isPrefixPath(path, mount string) bool {
	if path == mount {
		return true
	}
	if !strings.HasSuffix(mount, "/") {
		mount += "/"
	}
	return strings.HasPrefix(path, mount)
}

func sysDevPath(majorMinor string) (string, error) {
	// /sys/dev/block/MAJ:MIN -> symlink to device in sysfs
	p := filepath.Join("/sys/dev/block", majorMinor)
	target, err := os.Readlink(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(filepath.Join("/sys/dev/block", target)), nil
}

func resolveDevPath(devPath string) (string, error) {
	stat, err := os.Stat(devPath)
	if err != nil {
		return "", err
	}
	if (stat.Mode() & os.ModeDevice) == 0 {
		return "", fmt.Errorf("%q is not a device", devPath)
	}

	return filepath.Base(devPath), nil
}

func uuidForDevice(sysDevicePath string, devName string) (string, error) {
	// sysDevicePath -> DEVNAME from uevent
	var resolvedDevName string
	if sysDevicePath != "" {
		uevent := filepath.Join(sysDevicePath, "uevent")
		data, err := os.ReadFile(uevent)
		if err != nil {
			return "", err
		}

		for _, line := range strings.Split(string(data), "\n") {
			if after, ok := strings.CutPrefix(line, "DEVNAME="); ok {
				resolvedDevName = after
				break
			}
		}
		if resolvedDevName == "" {
			return "", fmt.Errorf("DEVNAME not found in %s", uevent)
		}
	}

	if resolvedDevName == "" && devName != "" {
		resolvedDevName = devName
	}

	if resolvedDevName == "" {
		return "", fmt.Errorf("device name not found")
	}

	// Match /dev/disk/by-uuid/* -> /dev/<devName>
	entries, err := os.ReadDir("/dev/disk/by-uuid")
	if err != nil {
		return "", err
	}

	baseResolvedDevName := filepath.Base(resolvedDevName)

	for _, e := range entries {
		link := filepath.Join("/dev/disk/by-uuid", e.Name())
		target, err := os.Readlink(link)
		if err != nil {
			continue
		}
		target = filepath.Base(target)
		if target == baseResolvedDevName {
			return e.Name(), nil
		}
	}

	return "", fmt.Errorf("uuid not found for device %s", baseResolvedDevName)
}

func LoadCachedSnapshotSize(snapshot string) (uint64, error) {
	data, err := os.ReadFile(snapshot + ".size")
	if err != nil {
		return 0, fmt.Errorf("read snapshot size cache %q: %w", snapshot+".size", err)
	}
	return ParseCachedSize(string(data))
}

func ParseCachedSize(value string) (uint64, error) {
	value = strings.ReplaceAll(value, "\n", "")
	fields := strings.Fields(value)
	if len(fields) == 1 {
		bytes, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid cached size %q", value)
		}
		return bytes, nil
	}
	if len(fields) != 2 {
		return 0, fmt.Errorf("invalid cached size %q", value)
	}
	parts := strings.Split(fields[0], ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("invalid cached size %q", value)
	}
	whole, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid cached size %q", value)
	}
	unit := map[string]uint64{"B": 1, "KB": 1024, "MB": 1024 * 1024, "GB": 1024 * 1024 * 1024}[fields[1]]
	if unit == 0 {
		return 0, fmt.Errorf("invalid cached size unit in %q", value)
	}
	if whole > ^uint64(0)/unit {
		return 0, fmt.Errorf("cached size overflows uint64")
	}
	result := whole * unit
	if len(parts) == 2 {
		if parts[1] == "" || unit == 1 {
			return 0, fmt.Errorf("invalid cached size fraction in %q", value)
		}
		fraction := new(big.Int)
		if _, ok := fraction.SetString(parts[1], 10); !ok {
			return 0, fmt.Errorf("invalid cached size fraction in %q", value)
		}
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(len(parts[1]))), nil)
		fraction.Mul(fraction, new(big.Int).SetUint64(unit))
		fraction.Quo(fraction, scale)
		if !fraction.IsUint64() || ^uint64(0)-result < fraction.Uint64() {
			return 0, fmt.Errorf("cached size overflows uint64")
		}
		result += fraction.Uint64()
	}
	return result, nil
}

func GetFileHistories(target_path, prefix, relativPath string, doHash bool) (fe []FileEntry, err error) {
	fe = make([]FileEntry, 0)

	snaps, err := LsSnapshotsFiltered(target_path, prefix)
	stdio.OutPrintf("Found %v snaps for given %s path\n", snaps, target_path)
	stdio.OutPrintf("The Relative path is: %s\n", relativPath)

	for _, snap := range snaps {
		newAbsPath := path.Join(target_path, snap, relativPath)
		ts, ts_found := retention.ParseSnapshotTimestamp(snap)

		fi, err := os.Lstat(newAbsPath)
		if err != nil || !ts_found {
			stdio.ErrPrintf("Stat File %s failed %v\nTimestamp parsed %v\n", newAbsPath, err, ts)
			continue
		}

		hash := ""
		if doHash && fi.Mode().IsRegular() {
			f, err := os.Open(newAbsPath)
			if err != nil {
				stdio.ErrPrintf("Opening file for hashing failed: %v", err)
			} else {
				defer f.Close()
				hasher := sha256.New()
				if _, err := io.Copy(hasher, f); err != nil {
					stdio.ErrPrintf("Error hashing: %v", err)
				} else {
					hash = fmt.Sprintf("%x", hasher.Sum(nil))
				}
			}
		}

		fe = append(fe, FileEntry{
			FullPath: newAbsPath,
			Created:  fi.ModTime(),
			SnapTime: ts,
			Hash:     hash,
		})
	}
	return
}

func GetFile(abs_path string, copyInto *os.File, callback ProgressReaderCallback) error {
	f, err := os.Open(abs_path)
	if err != nil {
		return err
	}
	defer f.Close()
	err = reflink.Reflink(copyInto, f, callback == nil)
	if err != nil {
		stdio.ErrPrintf("Reflink failed! Copying file...")
		info, err2 := os.Lstat(abs_path)

		var size int64 = 0
		if err2 != nil {
			stdio.ErrPrintf("Stat failed! No size available!")
		} else {
			size = info.Size()
		}

		pread := NewProgressReader(f, uint64(size), callback)
		n, err2 := io.Copy(copyInto, pread)
		if err2 != nil {
			stdio.ErrPrintf("Failed to copy file! Copied Bytes: %d, Error: %v", n, err2)
		}
	}
	return nil
}
