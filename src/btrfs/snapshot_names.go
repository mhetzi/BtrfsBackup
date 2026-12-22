package btrfs

import (
	"strings"
	"time"
)

// ParseSnapshotTimestamp extracts the timestamp from a dot-separated snapshot name.
func ParseSnapshotTimestamp(name string) (time.Time, bool) {
	components := strings.Split(name, ".")
	for index := len(components) - 1; index >= 0; index-- {
		created, err := time.Parse("2006-01-02T15:04:05-070000", components[index])
		if err == nil {
			return created, true
		}
	}
	return time.Time{}, false
}
