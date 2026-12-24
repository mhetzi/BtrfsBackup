package retention

import (
	"fmt"
	"mhetzi/btrfsBackup/config"
	"strconv"
	"strings"
	"time"
)

type retentionRule struct {
	count int
	unit  byte
}

func ParseRetention(value config.RetainString) (map[byte]int, error) {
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

func ParseSnapshotName(name string, snapshotPrefix string) (time.Time, bool) {
	if snapshotPrefix != "" {
		prefix := snapshotPrefix + "."
		if !strings.HasPrefix(name, prefix) {
			return time.Time{}, false
		}
		name = strings.TrimPrefix(name, prefix)
	}
	return ParseSnapshotTimestamp(name)
}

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
func SnapshotAgeUnit(age time.Duration) byte {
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

func SnapshotName(now time.Time, label string) string {
	name := now.Format("2006-01-02T15:04:05-070000")
	if label != "" {
		name += "." + label
	}
	return name
}

func ParseMinimumAge(value config.RetainString) (time.Duration, error) {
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
