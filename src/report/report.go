package report

import (
	"fmt"
	"io"
	"time"
)

type Report struct {
	started       time.Time
	Created       map[string][]string
	Transmitted   map[string][]string
	Deleted       map[string][]string
	TargetDeleted map[string][]string
}

func NewReport() *Report {
	return &Report{
		started:       time.Now(),
		Created:       make(map[string][]string, 10),
		Transmitted:   make(map[string][]string, 10),
		Deleted:       make(map[string][]string, 10),
		TargetDeleted: make(map[string][]string, 10),
	}
}

func (r *Report) PrintReport(stream io.Writer) {
	fmt.Fprintln(stream, "==== BtrfsBackup  Report ====")
	fmt.Fprintf(stream, "Duration: %s\n", time.Since(r.started).Round(time.Second))
	for volume, snapshots := range r.Created {
		fmt.Fprintf(stream, "    Volume %s:\n", volume)
		for _, snap := range snapshots {
			fmt.Fprintf(stream, "        +++ %s:\n", snap)
		}
	}

	for volume, snapshots := range r.Transmitted {
		fmt.Fprintf(stream, "    Target %s:\n", volume)
		for _, snap := range snapshots {
			fmt.Fprintf(stream, "        >>> %s:\n", snap)
		}
	}

	for volume, snapshots := range r.Deleted {
		fmt.Fprintf(stream, "    Volume %s:\n", volume)
		for _, snap := range snapshots {
			fmt.Fprintf(stream, "        --- %s:\n", snap)
		}
	}
	for target, snapshots := range r.TargetDeleted {
		fmt.Fprintf(stream, "    Target %s:\n", target)
		for _, snap := range snapshots {
			fmt.Fprintf(stream, "        --- %s:\n", snap)
		}
	}
	fmt.Fprintln(stream, "=== BtrfsBackup End Report ===")
}
