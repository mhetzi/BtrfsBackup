package btrfs

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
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
		}
	}
	return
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
