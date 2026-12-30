package utils

import "fmt"

func FormatBytes(value uint64) string {
	const unit = uint64(1024)
	gb := value / (unit * unit * unit)
	value %= unit * unit * unit
	mb := value / (unit * unit)
	value %= unit * unit
	kb := value / unit
	bytes := value % unit
	if gb != 0 {
		return fmt.Sprintf("%d.%s GB", gb, formatByteRemainder(mb))
	}
	if mb != 0 {
		return fmt.Sprintf("%d.%s MB", mb, formatByteRemainder(kb))
	}
	if kb != 0 {
		return fmt.Sprintf("%d.%s KB", kb, formatByteRemainder(bytes))
	}
	return fmt.Sprintf("%d B", bytes)
}

func formatByteRemainder(value uint64) string {
	if value == 0 {
		return "0"
	}
	return fmt.Sprintf("%03d", value)
}
