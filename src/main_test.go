package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestParseCLIHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"--help", "--receive"}} {
		options, err := parseCLIArgs(args)
		if err != nil {
			t.Fatalf("parseCLIArgs(%q) error = %v", args, err)
		}
		if !options.Help {
			t.Errorf("parseCLIArgs(%q).Help = false, want true", args)
		}
	}
}

func TestParseCLIGenerateAuthorizedKey(t *testing.T) {
	options, err := parseCLIArgs([]string{
		"--generate-authorized-key",
		"--restrict", "/backup",
		"--public-key", "/home/backup/.ssh/id_ed25519.pub",
	})
	if err != nil {
		t.Fatal(err)
	}
	if options.Mode != ModeAuthKey || options.RestrictPath != "/backup" || options.PublicKeyFile != "/home/backup/.ssh/id_ed25519.pub" {
		t.Fatalf("parsed options = %#v", options)
	}

	for _, args := range [][]string{
		{"--generate-authorized-key", "--public-key", "backup.pub"},
		{"--generate-authorized-key", "--restrict", "/backup"},
	} {
		if _, err := parseCLIArgs(args); err == nil {
			t.Errorf("parseCLIArgs(%q) unexpectedly succeeded", args)
		}
	}
}

func TestParseCLIBenchmarkRequiresTarget(t *testing.T) {
	if _, err := parseCLIArgs([]string{"--benchmark"}); err == nil {
		t.Fatal("--benchmark without --target unexpectedly succeeded")
	}

	options, err := parseCLIArgs([]string{"--benchmark", "--target", "xeon"})
	if err != nil {
		t.Fatal(err)
	}
	if options.Mode != ModeBenchmark || options.TargetName != "xeon" {
		t.Fatalf("parsed options = %#v", options)
	}
}

func TestParseCLIMonitor(t *testing.T) {
	options, err := parseCLIArgs([]string{"--monitor", "--config", "/tmp/btrfsBackup.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if options.Mode != ModeMonitor || options.ConfigFile != "/tmp/btrfsBackup.yaml" {
		t.Fatalf("parsed options = %#v", options)
	}
	if _, err := parseCLIArgs([]string{"--monitor", "unexpected"}); err == nil {
		t.Fatal("--monitor with positional arguments unexpectedly succeeded")
	}
}

func TestParseCLISnapshotLabel(t *testing.T) {
	options, err := parseCLIArgs([]string{"--snapshot", "--label", "before-update"})
	if err != nil {
		t.Fatal(err)
	}
	if options.Mode != ModeSnapshot || options.SnapshotLabel != "before-update" {
		t.Fatalf("parsed options = %#v", options)
	}

	for _, args := range [][]string{
		{"--label"},
		{"--label", ""},
		{"--label", "../before-update", "--snapshot"},
		{"--backup", "--label", "before-update"},
	} {
		if _, err := parseCLIArgs(args); err == nil {
			t.Errorf("parseCLIArgs(%q) unexpectedly succeeded", args)
		}
	}
}

func TestPrintUsage(t *testing.T) {
	var output bytes.Buffer
	if err := printUsage(&output); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Usage:", "--help, -h", "--receive", "--monitor", "--benchmark", "--label text", "--generate-authorized-key", "<btrfs send arguments>"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("help output does not contain %q", want)
		}
	}
}
