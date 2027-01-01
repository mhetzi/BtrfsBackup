package report

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"mhetzi/btrfsBackup/utils"
	"os"
	"time"
)

type TransmittedReportEntry struct {
	Snap  string
	Bytes uint64
}

type Report struct {
	Started       time.Time
	Ended         time.Time
	Created       map[string][]string
	Transmitted   map[string][]TransmittedReportEntry
	Deleted       map[string][]string
	TargetDeleted map[string][]string
	TotalBytes    uint64
}

func NewReport() *Report {
	return &Report{
		Started:       time.Now(),
		Ended:         time.Time{},
		Created:       make(map[string][]string, 10),
		Transmitted:   make(map[string][]TransmittedReportEntry, 10),
		Deleted:       make(map[string][]string, 10),
		TargetDeleted: make(map[string][]string, 10),
		TotalBytes:    0,
	}
}

func (r *Report) PrintReport(stream io.Writer) {
	fmt.Fprintln(stream, "\n\n==== BtrfsBackup  Report ====")
	for volume, snapshots := range r.Created {
		fmt.Fprintf(stream, "    Volume %s:\n", volume)
		for _, snap := range snapshots {
			fmt.Fprintf(stream, "        +++ %s:\n", snap)
		}
	}

	var total_size uint64 = 0

	for volume, snapshots := range r.Transmitted {
		fmt.Fprintf(stream, "    Target %s:\n", volume)
		for _, snap := range snapshots {
			fmt.Fprintf(stream, "        >>> %s:\n", snap.Snap)
			total_size += snap.Bytes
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
	fmt.Fprintf(stream, "Duration: %s Transfered: %s\n", time.Since(r.Started).Round(time.Second), utils.FormatBytes(total_size))
	fmt.Fprintln(stream, "=== BtrfsBackup End Report ===")
	r.TotalBytes = total_size
}

func (r *Report) ExportReport(file_path string) error {
	r.Ended = time.Now()

	p, err := os.OpenFile(file_path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open report file %q: %w", file_path, err)
	}
	defer p.Close()
	je := jsontext.NewEncoder(p)
	err = json.MarshalEncode(je, r, jsontext.Multiline(false))
	if err != nil {
		return fmt.Errorf("failed to encode report to file %q: %w", file_path, err)
	}
	p.Write([]byte("\n"))
	return nil
}
