package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestConfigYAMLMarshalRoundTrip(t *testing.T) {
	want := Config{
		ProgressReportSock: "/run/btrfs-backup.sock",
		RetainSnaps:        "1y 2m 4w 7d 2h",
		RetainTarget:       "3d",
		CompressStream:     true,
		Targets: []Target{{
			Path:     "/backup",
			Remote:   true,
			Username: "backup",
			Host:     "nas.example",
			Port:     22,
			Key:      "/etc/btrfs-backup/key",
			Name:     "nas",
		}},
		Volumes: []Volume{{
			SubvolPath:      "/home",
			SnapshotDir:     "/home/.snapshots",
			TargetName:      "nas",
			CompressStream:  false,
			RetainSnaps:     "7d",
			RetainTarget:    "1m",
			RetainSnapsMin:  "2d",
			RetainTargetMin: "7d",
		}},
	}

	data, err := yaml.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"progress_report_sock:", "retain_snaps:", "retain_snaps_min:", "retain_target_min:", "compress_stream:", "targets:", "subvol_path:", "snapshot_dir:", "target_name:"} {
		if !containsYAMLKey(data, key) {
			t.Fatalf("marshaled YAML does not contain %q:\n%s", key, data)
		}
	}

	var got Config
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.ProgressReportSock != want.ProgressReportSock || got.RetainSnaps != want.RetainSnaps || got.RetainSnapsMin != want.RetainSnapsMin || got.RetainTargetMin != want.RetainTargetMin || !got.CompressStream {
		t.Fatalf("config fields changed after round trip: got %#v", got)
	}
	if len(got.Targets) != 1 || got.Targets[0] != want.Targets[0] {
		t.Fatalf("targets changed after round trip: got %#v", got.Targets)
	}
	if len(got.Volumes) != 1 || got.Volumes[0] != want.Volumes[0] {
		t.Fatalf("volumes changed after round trip: got %#v", got.Volumes)
	}
}

func TestLoadConfigAppliesGlobalDefaults(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, "config.yaml")
	data := []byte(`compress_stream: true
cache_size_diff: true
retain_snaps: 1y
retain_snaps_min: 2d
retain_target: 1m
retain_target_min: 7d
volumes:
  - subvol_path: /home
    snapshot_dir: /snapshots
    target_name: backup
  - subvol_path: /var
    snapshot_dir: /snapshots
    target_name: backup
    compress_stream: false
    retain_snaps: 7d
    retain_snaps_min: 2d
    retain_target_min: 7d
`)
	if err := os.WriteFile(filename, data, 0600); err != nil {
		t.Fatal(err)
	}

	config, err := LoadConfig(filename, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Volumes) != 2 {
		t.Fatalf("got %d volumes, want 2", len(config.Volumes))
	}
	if !config.Volumes[0].CompressStream || config.Volumes[0].RetainSnaps != "1y" || config.Volumes[0].RetainSnapsMin != "2d" || config.Volumes[0].RetainTarget != "1m" || config.Volumes[0].RetainTargetMin != "7d" {
		t.Fatalf("global defaults not applied: %#v", config.Volumes[0])
	}
	if !config.Volumes[0].CacheSizeDiff {
		t.Fatal("global cache_size_diff default not applied")
	}
	if config.Volumes[1].CompressStream || config.Volumes[1].RetainSnaps != "7d" || config.Volumes[1].RetainSnapsMin != "2d" || config.Volumes[1].RetainTarget != "1m" || config.Volumes[1].RetainTargetMin != "7d" {
		t.Fatalf("volume overrides not preserved: %#v", config.Volumes[1])
	}
}

func TestLoadReceiverConfig(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, "config.yaml")
	data := []byte(`progress_report_sock: "/tmp/btrbk_progress.sock"

receiver:
  exclusive_targets: true
  lock_path: /tmp`)

	if err := os.WriteFile(filename, data, 0600); err != nil {
		t.Fatal(err)
	}

	config, err := LoadConfig(filename, nil)
	if err != nil {
		t.Fatal(err)
	}

	if config.Receiver == nil {
		t.Fatal("Receiver config is nil")
	}
	if !config.Receiver.ExclusiveTargets {
		t.Fatal("Receiver.ExclusiveTargets is false, want true")
	}
	if config.Receiver.LockPath == nil || *config.Receiver.LockPath != "/tmp" {
		t.Fatalf("Receiver.LockPath = %v, want /tmp", config.Receiver.LockPath)
	}
}

func containsYAMLKey(data []byte, key string) bool {
	for _, line := range splitLines(data) {
		if strings.Contains(line, key) {
			return true
		}
	}
	return false
}

func splitLines(data []byte) []string {
	lines := []string{}
	start := 0
	for index, value := range data {
		if value == '\n' {
			lines = append(lines, string(data[start:index]))
			start = index + 1
		}
	}
	if start < len(data) {
		lines = append(lines, string(data[start:]))
	}
	return lines
}
