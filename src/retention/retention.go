package retention

import (
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/config"
	"slices"
	"strconv"
	"strings"
	"time"
)

type RetentionRule map[byte]uint16

type RetentionObject[T any] struct {
	obj    T
	pushed bool
	age    time.Time
}

type RetentionEntry[Object any] struct {
	unit  byte
	array []RetentionObject[Object]
	count uint16
}

type Retention[Object any] struct {
	rule    RetentionRule
	bracket map[byte]*RetentionEntry[Object]
}

func NewRetention[T any](rule RetentionRule) *Retention[T] {
	br := make(map[byte]*RetentionEntry[T], len(rule))

	for unit, count := range rule {
		br[unit] = &RetentionEntry[T]{
			unit:  unit,
			array: make([]RetentionObject[T], 0, count+1),
			count: uint16(count),
		}
	}

	return &Retention[T]{
		rule:    rule,
		bracket: br,
	}
}

func (r *Retention[Object]) PrintRetention() {
	for unit, maxItems := range r.rule {
		stdio.OutPrintf("===   Unit %c with allowed entries %2d  ===\n", unit, maxItems)
		re, ok := r.bracket[unit]
		if !ok {
			stdio.ErrPrintf("| !!! No RetentionEntry found for unit !!!\n")
			continue
		}
		for _, obj := range re.array {
			stdio.OutPrintf("| Entry: %v, Pushed: %t\n", obj.obj, obj.pushed)
		}
		stdio.OutPrintf("=============================================\n")
	}
}

func (r *Retention[T]) CheckDuplicate(unit byte, age time.Time) bool {
	lastEntryIndex := len(r.bracket[unit].array) - 1

	if lastEntryIndex < 1 {
		return false
	}

	lastEntry := r.bracket[unit].array[lastEntryIndex]
	lYear, lMonth, lDay := lastEntry.age.Date()
	cYear, cMonth, cDay := age.Date()
	_, cWeek := age.ISOWeek()
	_, lWeek := lastEntry.age.ISOWeek()
	switch unit {
	case 'h':
		break
	case 'd':
		if lYear == cYear && lMonth == cMonth && lDay == cDay {
			return true
		}
	case 'w':
		if cWeek == lWeek {
			return true
		}
	case 'm':
		if lYear == cYear && lMonth == cMonth {
			return true
		}
	case 'y':
		if lYear == cYear {
			return true
		}
	default:
		stdio.ErrPrintf("CheckDuplicate(%c, %v): Unknown unit!\n", unit, age)
	}
	return false
}

func (r *Retention[T]) AddHigherEntry(unit byte, obj T, age time.Time) bool {
	var nextUnit byte = '-'
	switch unit {
	case 'h':
		nextUnit = 'd'
	case 'd':
		nextUnit = 'w'
	case 'w':
		nextUnit = 'm'
	case 'm':
		nextUnit = 'y'
	default:
		stdio.OutPrintf("Cant push %v to higher unit as %c!\n", obj, unit)
		return false
	}
	if nextUnit == '-' {
		return false
	}
	return r.AddEntryToBracket(nextUnit, obj, true, age)
}

func (r *Retention[T]) AddEntryToBracket(unit byte, entry T, pushed bool, age time.Time) bool {
	brArray, hasUnit := r.bracket[unit]
	if !hasUnit {
		stdio.OutPrintf("AddEntryToBracket(%c, %v, %v): Dont have Unit!\n", unit, entry, pushed)
		return r.AddHigherEntry(unit, entry, age)
	}

	isFull := len(brArray.array) >= int(brArray.count)
	isDuplicate := r.CheckDuplicate(unit, age)
	if isDuplicate {
		return false
	}
	if !isFull {
		brArray.array = append(brArray.array, RetentionObject[T]{
			obj:    entry,
			pushed: pushed,
			age:    age,
		})
		return true
	}

	hasPushed := false
	iPushed := 0
	for i, o := range brArray.array {
		if o.pushed {
			iPushed = i
			hasPushed = true
			break
		}
	}

	if hasPushed {
		brArray.array = slices.Delete(brArray.array, iPushed, iPushed+1)
		brArray.array = append(brArray.array, RetentionObject[T]{
			obj:    entry,
			pushed: pushed,
			age:    age,
		})
		return true
	}

	return r.AddHigherEntry(unit, entry, age)
}

func (r *Retention[T]) AddEntry(age time.Time, obj T) bool {
	unit := SnapshotAgeUnit(time.Since(age))
	return r.AddEntryToBracket(unit, obj, false, age)
}

func ParseRetention(value config.RetainString) (RetentionRule, error) {
	rules := make(RetentionRule, 2)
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
		rules[unit] = uint16(count)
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
