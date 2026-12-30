package report

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"time"
)

type Report struct {
	started       time.Time
	ended         time.Time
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
	fmt.Fprintln(stream, "\n\n==== BtrfsBackup  Report ====")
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

func (r *Report) ExportReport(file_path string) error {
	r.ended = time.Now()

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
