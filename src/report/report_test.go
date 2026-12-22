package report

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrintReportIncludesOperations(t *testing.T) {
	r := NewReport()
	r.Created["/source"] = []string{"/source/snapshot"}
	r.Transmitted["remote"] = []string{"/source/snapshot"}
	r.Deleted["/source"] = []string{"/source/old-snapshot"}
	r.TargetDeleted["remote"] = []string{"/target/old-snapshot"}

	var output bytes.Buffer
	r.PrintReport(&output)

	for _, want := range []string{
		"Duration:",
		"+++ /source/snapshot",
		">>> /source/snapshot",
		"--- /source/old-snapshot",
		"--- /target/old-snapshot",
		"=== BtrfsBackup End Report ===",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("report output does not contain %q:\n%s", want, output.String())
		}
	}
}
