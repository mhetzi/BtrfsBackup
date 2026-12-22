package btrfs

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSnapshotsToDeleteKeepsDiagnosticsOffStdout(t *testing.T) {
	oldStdout, oldStderr := stdout, stderr
	defer func() {
		stdout, stderr = oldStdout, oldStderr
	}()

	var stdoutBuffer, stderrBuffer bytes.Buffer
	stdout, stderr = &stdoutBuffer, &stderrBuffer

	snapshotsToDelete(
		[]SnapshotEntry{{path: "/backup/snapshot", created: time.Now().Add(-48 * time.Hour)}},
		map[byte]int{'d': 1},
		time.Now(),
	)

	if stdoutBuffer.Len() != 0 {
		t.Fatalf("cleanup diagnostics polluted stdout: %q", stdoutBuffer.String())
	}
	if stderrBuffer.Len() == 0 {
		t.Fatal("expected cleanup diagnostics on stderr")
	}
}

func TestLoadConfigKeepsTargetDiagnosticsOffStdout(t *testing.T) {
	oldStdout, oldStderr := stdout, stderr
	defer func() {
		stdout, stderr = oldStdout, oldStderr
	}()

	var stdoutBuffer, stderrBuffer bytes.Buffer
	stdout, stderr = &stdoutBuffer, &stderrBuffer
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("volumes:\n  - subvol_path: /source\n    snapshot_dir: /snapshots\n    target_names: [backup]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(configPath); err != nil {
		t.Fatal(err)
	}

	if stdoutBuffer.Len() != 0 {
		t.Fatalf("config diagnostics polluted stdout: %q", stdoutBuffer.String())
	}
	if stderrBuffer.Len() == 0 {
		t.Fatal("expected target diagnostics on stderr")
	}
}

func TestLabeledSnapshotNameRetainsTimestamp(t *testing.T) {
	now := time.Date(2026, time.December, 21, 12, 49, 36, 0, time.FixedZone("CET", 3600))
	name := "home." + snapshotName(now, "before-update")
	want, err := time.Parse("2006-01-02T15:04:05-070000", now.Format("2006-01-02T15:04:05-070000"))
	if err != nil {
		t.Fatal(err)
	}

	for _, prefix := range [][]string{{"home"}, {}} {
		got, ok := parseSnapshotName(name, prefix...)
		if !ok || !got.Equal(want) {
			t.Errorf("parseSnapshotName(%q, %q) = %v, %v; want %v, true", name, prefix, got, ok, want)
		}
	}
}
