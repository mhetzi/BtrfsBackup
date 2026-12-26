package btrfs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mhetzi/btrfsBackup/config"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestFormatBytesPadsRemainder(t *testing.T) {
	for value, want := range map[uint64]string{
		1024:       "1.0 KB",
		1024 + 99:  "1.099 KB",
		1024 + 100: "1.100 KB",
	} {
		if got := FormatBytes(value); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", value, got, want)
		}
	}
}

func TestNewTransferBackendLocalListsSnapshots(t *testing.T) {
	targetPath := t.TempDir()
	if err := os.Mkdir(filepath.Join(targetPath, "snapshot-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetPath, "not-a-snapshot"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	backend, err := NewTransferBackend(
		TargetConfig{Path: targetPath, Type: TARGET_LOCAL},
		VolumeConfig{},
		&bytes.Buffer{},
		&bytes.Buffer{},
		context.Background(),
		TransferCallbacks{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := backend.(*LocalBackend); !ok {
		t.Fatalf("backend type = %T, want *LocalBackend", backend)
	}

	snapshots, err := backend.GetSnapshots()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"snapshot-a"}; !reflect.DeepEqual(snapshots, want) {
		t.Fatalf("snapshots = %#v, want %#v", snapshots, want)
	}
	if err := backend.EndSession(); err != nil {
		t.Fatal(err)
	}
}

func TestLocalBackendTransfersSnapshotStream(t *testing.T) {
	binDir := t.TempDir()
	targetDir := t.TempDir()
	outputPath := filepath.Join(t.TempDir(), "received-stream")
	fakeBtrfs := filepath.Join(binDir, "btrfs")
	script := "#!/bin/sh\ncase \"$1\" in\nsend) printf 'snapshot-stream' ;;\nreceive) cat > \"$BTRFS_TEST_RECEIVED\" ;;\n*) exit 2 ;;\nesac\n"
	if err := os.WriteFile(fakeBtrfs, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BTRFS_TEST_RECEIVED", outputPath)

	backend := NewLocalBackend(
		TargetConfig{Path: targetDir, Type: TARGET_LOCAL},
		VolumeConfig{},
		&bytes.Buffer{},
		&bytes.Buffer{},
		context.Background(),
		TransferCallbacks{},
	)
	if err := backend.TransferSnapshot(SnapshotTransfer{Snapshot: "/snapshots/home.snap"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "snapshot-stream" {
		t.Fatalf("received stream = %q, want %q", got, "snapshot-stream")
	}
}

func TestLocalBackendCleansTargetSnapshots(t *testing.T) {
	targetDir := t.TempDir()
	now := time.Now()
	var names []string
	for index, age := range []time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour} {
		name := "laptop." + now.Add(-age).Format("2006-01-02T15:04:05-070000")
		if index == 1 {
			name += ".before-update"
		}
		names = append(names, name)
		if err := os.Mkdir(filepath.Join(targetDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	binDir := t.TempDir()
	deletedLog := filepath.Join(t.TempDir(), "deleted")
	fakeBtrfs := filepath.Join(binDir, "btrfs")
	script := "#!/bin/sh\n[ \"$1 $2\" = \"subvolume delete\" ] || exit 2\nprintf '%s\\n' \"$3\" >> \"$BTRFS_DELETE_LOG\"\n"
	if err := os.WriteFile(fakeBtrfs, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BTRFS_DELETE_LOG", deletedLog)

	backend := NewLocalBackend(
		config.TargetConfig{Path: targetDir},
		config.VolumeConfig{},
		&bytes.Buffer{},
		&bytes.Buffer{},
		context.Background(),
		TransferCallbacks{},
	)
	result, err := backend.Clean("1h", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.DeletedSnapshots) != 2 {
		t.Fatalf("deleted snapshots = %#v, want 2", result.DeletedSnapshots)
	}
	if filepath.Base(result.DeletedSnapshots[0]) != names[1] ||
		filepath.Base(result.DeletedSnapshots[1]) != names[0] {
		t.Fatalf("deleted snapshots = %#v, want oldest snapshots %q and %q", result.DeletedSnapshots, names[1], names[0])
	}
}

func TestAcquireTargetLockWaitsAndHonorsCancellation(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "target.lock")
	holder := flock.New(lockPath)
	locked, err := holder.TryLock()
	if err != nil || !locked {
		t.Fatalf("acquire holder lock = (%t, %v)", locked, err)
	}
	defer holder.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if unlock, err := acquireTargetLock(ctx, lockPath, false); err == nil {
		if unlock != nil {
			_ = unlock()
		}
		t.Fatal("acquireTargetLock() unexpectedly acquired a held lock")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquireTargetLock() error = %v, want context deadline", err)
	}
}

func TestNewTransferBackendRejectsUnsupportedType(t *testing.T) {
	_, err := NewTransferBackend(
		config.TargetConfig{Path: t.TempDir(), Type: "https"},
		config.VolumeConfig{},
		&bytes.Buffer{},
		&bytes.Buffer{},
		context.Background(),
		TransferCallbacks{},
	)
	if err == nil {
		t.Fatal("expected unsupported backend type to be rejected")
	}
}

func TestNewTransferBackendRejectsMissingSSHHost(t *testing.T) {
	_, err := NewTransferBackend(
		config.TargetConfig{Path: t.TempDir(), Type: config.TARGET_SSH, Username: "backup"},
		config.VolumeConfig{},
		&bytes.Buffer{},
		&bytes.Buffer{},
		context.Background(),
		TransferCallbacks{},
		false,
	)
	if err == nil {
		t.Fatal("expected SSH backend to require a host")
	}
}

func TestSSHBackendEndSessionWaitsForStderrCopy(t *testing.T) {
	binDir := t.TempDir()
	fakeSSH := filepath.Join(binDir, "ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nprintf 'ssh diagnostic\\n' >&2\ncat >/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	stdoutBuffer := &bytes.Buffer{}
	stderrBuffer := &bytes.Buffer{}
	var stdout io.Writer = stdoutBuffer
	var stderr io.Writer = stderrBuffer
	backend, err := NewSSHBackend(
		config.TargetConfig{Username: "backup", Host: "test"},
		config.VolumeConfig{},
		&stdout,
		&stderr,
		context.Background(),
		TransferCallbacks{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.EndSession(); err != nil {
		t.Fatalf("EndSession() error = %v", err)
	}
	if !strings.Contains(stderrBuffer.String(), "ssh diagnostic") {
		t.Fatalf("captured stderr = %q", stderrBuffer.String())
	}
}

func TestSSHBackendReadResponse(t *testing.T) {
	payload, err := json.Marshal(FromReceiverMetadata{Version: PROTO_VER, SnapshotList: []string{"snapshot-a"}})
	if err != nil {
		t.Fatal(err)
	}
	var response bytes.Buffer
	if _, err := response.WriteString(ResponseEnvelopeMagic); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&response, binary.LittleEndian, uint32(len(payload))); err != nil {
		t.Fatal(err)
	}
	if _, err := response.Write(payload); err != nil {
		t.Fatal(err)
	}

	backend := SSHBackend{ssh_out: bufio.NewReader(&response)}
	got, err := backend.read_response()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.SnapshotList, []string{"snapshot-a"}) {
		t.Fatalf("snapshot list = %#v", got.SnapshotList)
	}
}

func TestSSHBackendReadResponseReportsOutdatedServerProtocol(t *testing.T) {
	payload, err := json.Marshal(FromReceiverMetadata{Version: PROTO_VER - 1})
	if err != nil {
		t.Fatal(err)
	}
	var response bytes.Buffer
	if _, err := response.WriteString(ResponseEnvelopeMagic); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&response, binary.LittleEndian, uint32(len(payload))); err != nil {
		t.Fatal(err)
	}
	if _, err := response.Write(payload); err != nil {
		t.Fatal(err)
	}

	backend := SSHBackend{ssh_out: bufio.NewReader(&response)}
	if _, err := backend.read_response(); err == nil ||
		!strings.Contains(err.Error(), "is older than client protocol version") ||
		!strings.Contains(err.Error(), "update btrfsBackup on the server") {
		t.Fatalf("read_response() error = %v, want explicit outdated-server guidance", err)
	}
}

func TestSSHBackendReadResponseExplainsMissingServerResponse(t *testing.T) {
	backend := SSHBackend{ssh_out: bufio.NewReader(bytes.NewReader(nil))}
	_, err := backend.read_response()
	if !errors.Is(err, io.EOF) ||
		!strings.Contains(err.Error(), "server may be outdated or crashed") ||
		!strings.Contains(err.Error(), "update/check the server binary") {
		t.Fatalf("read_response() error = %v, want EOF with server-update guidance", err)
	}
}

func TestSSHBackendReadResponseExplainsUnexpectedServerOutput(t *testing.T) {
	backend := SSHBackend{ssh_out: bufio.NewReader(strings.NewReader("old server output"))}
	_, err := backend.read_response()
	if err == nil ||
		!strings.Contains(err.Error(), "server may be outdated") ||
		!strings.Contains(err.Error(), "forced command") {
		t.Fatalf("read_response() error = %v, want compatibility guidance", err)
	}
}

func TestReceiverResponseErrorPreservesParentMissing(t *testing.T) {
	err := receiverResponseError(&FromReceiverMetadata{
		Error: ErrReceiveParentMissing.Error(),
	})
	if !errors.Is(err, ErrReceiveParentMissing) {
		t.Fatalf("receiver response error = %v, want parent missing", err)
	}
}

type limitedReadReader struct {
	reader io.Reader
	limit  int
}

func (reader limitedReadReader) Read(buffer []byte) (int, error) {
	if len(buffer) > reader.limit {
		buffer = buffer[:reader.limit]
	}
	return reader.reader.Read(buffer)
}

func TestReadTransferChunkCombinesShortReads(t *testing.T) {
	source := limitedReadReader{reader: strings.NewReader("abcdefghij"), limit: 2}
	buffer := make([]byte, 6)

	n, final, err := readTransferChunk(source, buffer)
	if err != nil || final || n != 6 || string(buffer[:n]) != "abcdef" {
		t.Fatalf("first read = (%d, %t, %v), bytes %q", n, final, err, buffer[:n])
	}

	n, final, err = readTransferChunk(source, buffer)
	if err != nil || !final || n != 4 || string(buffer[:n]) != "ghij" {
		t.Fatalf("final read = (%d, %t, %v), bytes %q", n, final, err, buffer[:n])
	}

	n, final, err = readTransferChunk(source, buffer)
	if err != nil || !final || n != 0 {
		t.Fatalf("EOF read = (%d, %t, %v), want (0, true, nil)", n, final, err)
	}
}

func TestSSHBenchmarkTransferFramesAndAcknowledgesPayload(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	backend := &SSHBackend{
		ssh_in:  client,
		ssh_out: bufio.NewReader(client),
	}
	serverErr := make(chan error, 1)
	go func() {
		magic := make([]byte, len(ReceiveEnvelopeMagic))
		if _, err := io.ReadFull(server, magic); err != nil {
			serverErr <- err
			return
		}
		if string(magic) != ReceiveEnvelopeMagic {
			serverErr <- fmt.Errorf("request magic = %q", magic)
			return
		}
		var metadataLength uint32
		if err := binary.Read(server, binary.LittleEndian, &metadataLength); err != nil {
			serverErr <- err
			return
		}
		metadataBytes := make([]byte, metadataLength)
		if _, err := io.ReadFull(server, metadataBytes); err != nil {
			serverErr <- err
			return
		}
		var metadata ToReceiverMetadata
		if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
			serverErr <- err
			return
		}
		if !metadata.BenchmarkStart || metadata.SizeBytes != 7 {
			serverErr <- fmt.Errorf("benchmark start = %#v, want 7 bytes", metadata)
			return
		}
		writeResponse := func(response FromReceiverMetadata) error {
			payload, err := json.Marshal(response)
			if err != nil {
				return err
			}
			if _, err := io.WriteString(server, ResponseEnvelopeMagic); err != nil {
				return err
			}
			if err := binary.Write(server, binary.LittleEndian, uint32(len(payload))); err != nil {
				return err
			}
			_, err = server.Write(payload)
			return err
		}
		if err := writeResponse(FromReceiverMetadata{Version: PROTO_VER}); err != nil {
			serverErr <- err
			return
		}

		var received uint64
		var expectedSequence uint64 = 1
		for {
			frame, err := ReadTransferFrame(server)
			if err != nil {
				serverErr <- err
				return
			}
			if frame.Sequence != expectedSequence {
				serverErr <- fmt.Errorf("frame sequence = %d, want %d", frame.Sequence, expectedSequence)
				return
			}
			if frame.Type == TransferFrameData {
				received += uint64(len(frame.Payload))
				expectedSequence++
				response := TransferFrame{
					Type:     TransferFrameResponse,
					Sequence: frame.Sequence,
				}
				response.Payload = binary.BigEndian.AppendUint64(response.Payload, uint64(len(frame.Payload)))
				if err := WriteTransferFrame(server, response); err != nil {
					serverErr <- err
					return
				}
			} else {
				if received != 7 {
					serverErr <- fmt.Errorf("received %d benchmark bytes, want 7", received)
					return
				}
				if err := WriteTransferFrame(server, TransferFrame{
					Type:     TransferFrameEnd,
					Sequence: frame.Sequence,
				}); err != nil {
					serverErr <- err
					return
				}
				serverErr <- nil
				return
			}
		}
	}()

	elapsed, err := backend.BenchmarkTransfer(7, 3, []byte("abc"))
	if err != nil {
		t.Fatal(err)
	}
	if elapsed <= 0 {
		t.Fatalf("benchmark duration = %s, want positive duration", elapsed)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestSSHEndSessionSendsExplicitExit(t *testing.T) {
	client, server := net.Pipe()
	backend := &SSHBackend{
		target:  TargetConfig{Name: "test"},
		ssh_in:  client,
		ssh_out: bufio.NewReader(client),
	}

	serverErr := make(chan error, 1)
	go func() {
		magic := make([]byte, len(ReceiveEnvelopeMagic))
		if _, err := io.ReadFull(server, magic); err != nil {
			serverErr <- err
			return
		}
		if string(magic) != ReceiveEnvelopeMagic {
			serverErr <- fmt.Errorf("request magic = %q", magic)
			return
		}
		var metadataLength uint32
		if err := binary.Read(server, binary.LittleEndian, &metadataLength); err != nil {
			serverErr <- err
			return
		}
		metadataBytes := make([]byte, metadataLength)
		if _, err := io.ReadFull(server, metadataBytes); err != nil {
			serverErr <- err
			return
		}
		var metadata ToReceiverMetadata
		if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
			serverErr <- err
			return
		}
		if !metadata.Exit {
			serverErr <- fmt.Errorf("exit metadata = %#v", metadata)
			return
		}
		response, err := json.Marshal(FromReceiverMetadata{Version: PROTO_VER})
		if err != nil {
			serverErr <- err
			return
		}
		if _, err := io.WriteString(server, ResponseEnvelopeMagic); err != nil {
			serverErr <- err
			return
		}
		if err := binary.Write(server, binary.LittleEndian, uint32(len(response))); err != nil {
			serverErr <- err
			return
		}
		if _, err := server.Write(response); err != nil {
			serverErr <- err
			return
		}
		serverErr <- nil
	}()

	if err := backend.EndSession(); err != nil {
		t.Fatal(err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	_ = server.Close()
}

func TestSSHEndFrameRequiresCompletionAcknowledgement(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	backend := &SSHBackend{
		ssh_in:  client,
		ssh_out: bufio.NewReader(client),
	}

	serverErr := make(chan error, 1)
	go func() {
		frame, err := ReadTransferFrame(server)
		if err != nil {
			serverErr <- err
			return
		}
		if frame.Type != TransferFrameEnd || frame.Sequence != 3 {
			serverErr <- fmt.Errorf("end frame = %#v", frame)
			return
		}
		payload, err := json.Marshal(FromReceiverMetadata{
			Version:       PROTO_VER,
			FrameSequence: frame.Sequence,
		})
		if err != nil {
			serverErr <- err
			return
		}
		if _, err := io.WriteString(server, ResponseEnvelopeMagic); err != nil {
			serverErr <- err
			return
		}
		if err := binary.Write(server, binary.LittleEndian, uint32(len(payload))); err != nil {
			serverErr <- err
			return
		}
		_, err = server.Write(payload)
		serverErr <- err
	}()

	if err := backend.sendEndFrame(3, 10); err == nil || !strings.Contains(err.Error(), "did not confirm successful transfer completion") {
		t.Fatalf("sendEndFrame() error = %v, want missing-completion error", err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}
