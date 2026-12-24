package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testAttribute(kind AttributeType, value []byte) []byte {
	buffer := make([]byte, 4+len(value))
	binary.LittleEndian.PutUint16(buffer[0:2], uint16(kind))
	binary.LittleEndian.PutUint16(buffer[2:4], uint16(len(value)))
	copy(buffer[4:], value)
	return buffer
}

func testStream(commandType CommandType, payload []byte) []byte {
	stream := bytes.NewBufferString(streamMagic)
	_ = binary.Write(stream, binary.LittleEndian, uint32(streamVersion))
	header := make([]byte, 10)
	binary.LittleEndian.PutUint32(header[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint16(header[4:6], uint16(commandType))
	check := append(append([]byte(nil), header...), payload...)
	binary.LittleEndian.PutUint32(check[6:10], btrfsCRC32C(check))
	stream.Write(check)
	return stream.Bytes()
}

func TestBtrfsReaderNext(t *testing.T) {
	payload := append(testAttribute(AttrPath, []byte("home/user\x00")), testAttribute(AttrCtransid, uint64Bytes(42))...)
	reader, err := NewBtrfsReader(bytes.NewReader(testStream(CmdSubvol, payload)))
	if err != nil {
		t.Fatal(err)
	}
	command, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	if command.Header.Type != CmdSubvol || len(command.Attributes) != 2 {
		t.Fatalf("unexpected command: %#v", command)
	}
	path, err := command.String(AttrPath)
	if err != nil || path != "home/user" {
		t.Fatalf("path = %q, err = %v", path, err)
	}
	ctransid, err := command.Uint64(AttrCtransid)
	if err != nil || ctransid != 42 {
		t.Fatalf("ctransid = %d, err = %v", ctransid, err)
	}
	if _, err := reader.Next(); err != io.EOF {
		t.Fatalf("end error = %v, want io.EOF", err)
	}
}

func TestBtrfsReaderRejectsBadCRC(t *testing.T) {
	stream := testStream(CmdEnd, nil)
	stream[len(stream)-1] ^= 1
	reader, err := NewBtrfsReader(bytes.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Next(); err == nil {
		t.Fatal("expected CRC32C error")
	}
}

func TestCountChangedBytesUsesUpdateExtent(t *testing.T) {
	payload := testAttribute(AttrSize, uint64Bytes(4096))
	changed, err := countChangedBytes(bytes.NewReader(testStream(CmdUpdateExtent, payload)))
	if err != nil {
		t.Fatal(err)
	}
	if changed != 4096 {
		t.Fatalf("changed = %d, want 4096", changed)
	}
}

func TestFormatBytes(t *testing.T) {
	const unit = uint64(1024)
	tests := map[uint64]string{
		0:                      "0 B",
		unit - 1:               "1023 B",
		unit:                   "1.0 KB",
		unit * unit:            "1.0 MB",
		unit * unit * unit:     "1.0 GB",
		unit*unit + 5*unit + 2: "1.5 MB",
	}
	for value, want := range tests {
		if got := formatBytes(value); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", value, got, want)
		}
	}
}

func TestBtrfsSendCommandWithHostSpawn(t *testing.T) {
	options, err := parseCLIArgs([]string{"--host-spawn", "-p", "/old", "/new"})
	if err != nil {
		t.Fatal(err)
	}
	if options.Mode != ModeCounting {
		t.Fatalf("mode = %q, want %q", options.Mode, ModeCounting)
	}
	if !options.HostSpawn {
		t.Fatal("host-spawn flag was not recognized")
	}
	command := btrfsSendCommand(options.HostSpawn, options.SendArgs)
	if filepath.Base(command.Path) != "host-spawn" {
		t.Fatalf("command path = %q, want host-spawn", command.Path)
	}
	want := []string{"host-spawn", "-no-pty", "btrfs", "send", "--no-data", "-p", "/old", "/new"}
	got := command.Args
	if len(got) != len(want) {
		t.Fatalf("command args = %#v, want %#v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("command args = %#v, want %#v", got, want)
		}
	}
}

func TestBtrfsSnapshotSendCommandUsesParent(t *testing.T) {
	command := btrfsSnapshotSendCommand("/snap/home.2026-08-27T19:18:14+020000", "/snap/home.2026-08-27T19:18:17+020000", true)
	want := []string{"btrfs", "send", "--compressed-data", "-p", "/snap/home.2026-08-27T19:18:14+020000", "/snap/home.2026-08-27T19:18:17+020000"}
	if len(command.Args) != len(want) {
		t.Fatalf("args = %#v, want %#v", command.Args, want)
	}
	for index := range want {
		if command.Args[index] != want[index] {
			t.Fatalf("args = %#v, want %#v", command.Args, want)
		}
	}
}

func TestBtrfsSnapshotSendCommandWithoutParent(t *testing.T) {
	command := btrfsSnapshotSendCommand("", "/snap/home.2026-08-27T19:18:17+020000", false)
	want := []string{"btrfs", "send", "/snap/home.2026-08-27T19:18:17+020000"}
	if len(command.Args) != len(want) {
		t.Fatalf("args = %#v, want %#v", command.Args, want)
	}
	for index := range want {
		if command.Args[index] != want[index] {
			t.Fatalf("args = %#v, want %#v", command.Args, want)
		}
	}
}

func TestParseSnapshotModes(t *testing.T) {
	for _, test := range []struct {
		args []string
		mode Mode
	}{
		{[]string{"--snapshot", "--config", "backup.yaml"}, ModeSnapshot},
		{[]string{"--clean", "--config", "backup.yaml"}, ModeClean},
		{[]string{"--backup", "--config", "backup.yaml"}, ModeBackup},
		{[]string{"--all", "--config", "backup.yaml"}, ModeAll},
		{[]string{"--both", "--config", "backup.yaml"}, ModeAll},
		{[]string{"--receive"}, ModeReceive},
	} {
		options, err := parseCLIArgs(test.args)
		if err != nil {
			t.Fatal(err)
		}
		if options.Mode != test.mode || (test.mode != ModeReceive && options.ConfigFile != "backup.yaml") {
			t.Fatalf("options = %#v, want mode %q and config backup.yaml", options, test.mode)
		}
	}
	if _, err := parseCLIArgs([]string{"--receive", "/backup/btrfs"}); err == nil {
		t.Fatal("expected receive mode to reject a command-line target path")
	}
	options, err := parseCLIArgs([]string{"--receive", "--restrict", "/mnt/archiv/marcel-laptop"})
	if err != nil || options.RestrictPath != "/mnt/archiv/marcel-laptop" {
		t.Fatalf("receive options = %#v, err = %v", options, err)
	}
}

func TestReceiveStreamReadsEnvelopeBeforeBtrfsStream(t *testing.T) {
	metadata, err := json.Marshal(btrfs.ReceiveMetadata{Version: 1, Snapshot: "home.snap", TargetPath: "/backup/btrfs"})
	if err != nil {
		t.Fatal(err)
	}
	envelope := bytes.NewBufferString(btrfs.receiveEnvelopeMagic)
	if err := binary.Write(envelope, binary.LittleEndian, uint32(len(metadata))); err != nil {
		t.Fatal(err)
	}
	envelope.Write(metadata)
	stream := testStream(CmdEnd, nil)
	envelope.Write(stream)

	rawStream, gotMetadata, err := receiveStream(bytes.NewReader(envelope.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if gotMetadata == nil || gotMetadata.Snapshot != "home.snap" {
		t.Fatalf("metadata = %#v", gotMetadata)
	}
	reader, err := NewBtrfsReader(rawStream)
	if err != nil {
		t.Fatal(err)
	}
	if command, err := reader.Next(); err != nil || command.Header.Type != CmdEnd {
		t.Fatalf("command = %#v, err = %v", command, err)
	}
}

func TestReceiveStreamRequiresEnvelope(t *testing.T) {
	if _, _, err := receiveStream(bytes.NewReader(testStream(CmdEnd, nil))); err == nil {
		t.Fatal("expected receive envelope error")
	}
}

func TestReceivedSnapshotPathRejectsTraversal(t *testing.T) {
	if _, err := receivedSnapshotPath("/backup", "../other"); err == nil {
		t.Fatal("expected snapshot path traversal to be rejected")
	}
	path, err := receivedSnapshotPath("/backup", "home.snap")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/backup/home.snap" {
		t.Fatalf("path = %q", path)
	}
}

func TestWriteReceiveEnvelope(t *testing.T) {
	var buffer bytes.Buffer
	metadata := ReceiveMetadata{
		Version:         1,
		Snapshot:        "home.snap",
		TargetPath:      "/backup",
		RetainTarget:    "31d 4w 2m",
		RetainTargetMin: "7d",
	}
	if err := writeReceiveEnvelope(&buffer, metadata); err != nil {
		t.Fatal(err)
	}
	_, got, err := receiveStream(bytes.NewReader(buffer.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if *got != metadata {
		t.Fatalf("metadata = %#v, want %#v", *got, metadata)
	}
}

func TestReceiveEnvelopeCanContainMetadataWithoutStream(t *testing.T) {
	var buffer bytes.Buffer
	metadata := ReceiveMetadata{Version: 1, TargetPath: "/backup", RetainTarget: "1d"}
	if err := writeReceiveEnvelope(&buffer, metadata); err != nil {
		t.Fatal(err)
	}
	stream, got, err := receiveStream(bytes.NewReader(buffer.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if got.RetainTarget != metadata.RetainTarget || stream.Buffered() != 0 {
		t.Fatalf("metadata = %#v, buffered stream = %d", got, stream.Buffered())
	}
}

func TestReceiveCommandForRemoteTarget(t *testing.T) {
	target := Target{Remote: true, Username: "backup", Host: "nas.example", Port: 2222, Key: "/tmp/key", Path: "/archive"}
	command, input, output, err := receiveCommand(target)
	if err != nil {
		t.Fatal(err)
	}
	input.Close()
	output.Close()
	want := []string{"ssh", "-T", "-p", "2222", "-i", "/tmp/key", "backup@nas.example"}
	if len(command.Args) != len(want) {
		t.Fatalf("args = %#v, want %#v", command.Args, want)
	}
	for index := range want {
		if command.Args[index] != want[index] {
			t.Fatalf("args = %#v, want %#v", command.Args, want)
		}
	}
}

func TestParseCachedSize(t *testing.T) {
	for value, want := range map[string]uint64{
		"800.0 MB": 800 * 1024 * 1024,
		"1.5 MB":   3 * 1024 * 1024 / 2,
		"9.947 MB": 9*1024*1024 + 947*1024*1024/1000,
		"4096":     4096,
	} {
		got, err := parseCachedSize(value)
		if err != nil || got != want {
			t.Errorf("parseCachedSize(%q) = %d, %v; want %d", value, got, err, want)
		}
	}
}

func TestValidateRestrictedPath(t *testing.T) {
	for _, target := range []string{
		"/mnt/archiv/marcel-laptop",
		"/mnt/archiv/marcel-laptop/home",
		"/mnt/archiv/marcel-laptop-old",
	} {
		err := validateRestrictedPath(target, "/mnt/archiv/marcel-laptop")
		if target == "/mnt/archiv/marcel-laptop-old" {
			if err == nil {
				t.Errorf("target %q was unexpectedly allowed", target)
			}
		} else if err != nil {
			t.Errorf("target %q was rejected: %v", target, err)
		}
	}
	if err := validateRestrictedPath("/mnt/archiv/marcel-laptop/../other", "/mnt/archiv/marcel-laptop"); err == nil {
		t.Fatal("path traversal target was unexpectedly allowed")
	}
}

func TestReceiveLogTag(t *testing.T) {
	if receiveLogTag != "btrfs-backup-receive" {
		t.Fatalf("receive log tag = %q", receiveLogTag)
	}
}

func TestBtrfsTestStreamFixtures(t *testing.T) {
	paths, err := filepath.Glob("test/btrfs_test_streams/*")
	if err != nil {
		t.Fatal(err)
	}
	streamCount := 0
	for _, path := range paths {
		if filepath.Ext(path) == ".err" {
			continue
		}
		streamCount++
		t.Run(filepath.Base(path), func(t *testing.T) {
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			reader, err := NewBtrfsReader(file)
			if err != nil {
				t.Fatal(err)
			}
			commandCount := 0
			for {
				command, err := reader.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				commandCount++
				if command.Header.Length == 0 && command.Header.Type != CmdEnd {
					t.Fatalf("command %d has an empty payload", command.Header.Type)
				}
			}
			if commandCount == 0 {
				t.Fatal("stream contains no commands")
			}

			if _, err := file.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			changed, err := countChangedBytes(file)
			if err != nil {
				t.Fatal(err)
			}
			if changed == 0 {
				t.Fatal("stream contains no changed bytes")
			}
		})
	}
	if streamCount == 0 {
		t.Fatal("no btrfs stream fixtures found")
	}
}

func TestParseRetention(t *testing.T) {
	rules, err := ParseRetention("1y 2m 4w 7d 2h")
	if err != nil {
		t.Fatal(err)
	}
	for unit, want := range map[byte]int{'y': 1, 'm': 2, 'w': 4, 'd': 7, 'h': 2} {
		if rules[unit] != want {
			t.Errorf("rule %q = %d, want %d", unit, rules[unit], want)
		}
	}
}

func TestParseMinimumAge(t *testing.T) {
	age, err := ParseMinimumAge("2d")
	if err != nil || age != 48*time.Hour {
		t.Fatalf("age = %s, err = %v; want 48h", age, err)
	}
	if _, err := ParseMinimumAge("2d 1w"); err == nil {
		t.Fatal("expected multiple minimum durations to be rejected")
	}
}

func TestSnapshotsToDeleteRespectsMinimumAge(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	snapshots := []snapshotEntry{{path: "/snap/recent", created: now.Add(-time.Hour)}}
	paths := SnapshotsToDelete(snapshots, map[byte]int{'h': 0}, now, 2*24*time.Hour)
	if len(paths) != 0 {
		t.Fatalf("paths to delete = %#v, want no paths", paths)
	}
}

func TestSnapshotsToDeleteKeepsNewestPerAgeUnit(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	snapshots := []snapshotEntry{
		{path: "/snap/h-old", created: now.Add(-3 * 24 * time.Hour)},
		{path: "/snap/h-new", created: now.Add(-2 * time.Hour)},
		{path: "/snap/h-newest", created: now.Add(-time.Hour)},
		{path: "/snap/d-old", created: now.Add(-6 * 24 * time.Hour)},
		{path: "/snap/d-new", created: now.Add(-2 * 24 * time.Hour)},
	}
	paths := SnapshotsToDelete(snapshots, map[byte]int{'h': 1, 'd': 1}, now)
	if len(paths) != 3 {
		t.Fatalf("paths to delete = %#v, want 3 paths", paths)
	}
	for _, want := range []string{"/snap/h-old", "/snap/h-new", "/snap/d-old"} {
		found := false
		for _, path := range paths {
			if path == want {
				found = true
			}
		}
		if !found {
			t.Errorf("paths to delete = %#v, missing %q", paths, want)
		}
	}
}

func TestLatestSnapshot(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"2026-08-20T12:00:00+000000",
		"2026-08-21T12:00:00+000000",
		"not-a-snapshot",
	} {
		if err := os.Mkdir(filepath.Join(dir, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := LatestSnapshot(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "2026-08-21T12:00:00+000000")
	if latest != want {
		t.Fatalf("latest snapshot = %q, want %q", latest, want)
	}
}

func TestLatestSnapshotFiltersVolumePrefix(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"home.2026-08-20T12:00:00+000000",
		"home.2026-08-21T12:00:00+000000",
		"var.2026-08-22T12:00:00+000000",
	} {
		if err := os.Mkdir(filepath.Join(dir, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := LatestSnapshot(dir, "", "home")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "home.2026-08-21T12:00:00+000000")
	if latest != want {
		t.Fatalf("latest home snapshot = %q, want %q", latest, want)
	}
}

func TestRemoveSnapshotSizeCache(t *testing.T) {
	snapshot := filepath.Join(t.TempDir(), "2026-08-21T12:00:00+000000")
	cachePath := snapshot + ".size"
	if err := os.WriteFile(cachePath, []byte("1.0 MB\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveSnapshotSizeCache(snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("size cache still exists, stat error = %v", err)
	}
	if err := RemoveSnapshotSizeCache(snapshot); err != nil {
		t.Fatal(err)
	}
}

func uint64Bytes(value uint64) []byte {
	buffer := make([]byte, 8)
	binary.LittleEndian.PutUint64(buffer, value)
	return buffer
}
