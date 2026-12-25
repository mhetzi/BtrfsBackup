package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"mhetzi/btrfsBackup/btrfs"
)

func TestRejectReceiveProtocolVersionSendsServerVersion(t *testing.T) {
	var wire bytes.Buffer
	if err := rejectReceiveProtocolVersion(bufio.NewWriter(&wire), btrfs.PROTO_VER-1); err == nil {
		t.Fatal("expected protocol version rejection")
	}

	reader := bytes.NewReader(wire.Bytes())
	magic := make([]byte, len(btrfs.ResponseEnvelopeMagic))
	if _, err := io.ReadFull(reader, magic); err != nil {
		t.Fatal(err)
	}
	if string(magic) != btrfs.ResponseEnvelopeMagic {
		t.Fatalf("response magic = %q", magic)
	}
	var metadataLength uint32
	if err := binary.Read(reader, binary.LittleEndian, &metadataLength); err != nil {
		t.Fatal(err)
	}
	metadataBytes := make([]byte, metadataLength)
	if _, err := io.ReadFull(reader, metadataBytes); err != nil {
		t.Fatal(err)
	}
	var response btrfs.FromReceiverMetadata
	if err := json.Unmarshal(metadataBytes, &response); err != nil {
		t.Fatal(err)
	}
	if response.Version != btrfs.PROTO_VER {
		t.Fatalf("response version = %d, want server protocol version %d", response.Version, btrfs.PROTO_VER)
	}
	if !response.Bye || !strings.Contains(response.Error, "unsupported receive protocol version") {
		t.Fatalf("rejection response = %#v", response)
	}
}

func TestWriteResponseEnvelopeFlushesBufferedOutput(t *testing.T) {
	var wire bytes.Buffer
	writer := bufio.NewWriter(&wire)
	if err := writeResponseEnvelope(writer, btrfs.FromReceiverMetadata{Version: btrfs.PROTO_VER}); err != nil {
		t.Fatal(err)
	}
	if wire.Len() == 0 {
		t.Fatal("response was not flushed to the underlying output")
	}
}

func TestWaitForReceiveLockStopsWhenSSHInputCloses(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "target.lock")
	holder, waiter := flock.New(lockPath), flock.New(lockPath)
	locked, err := holder.TryLock()
	if err != nil || !locked {
		t.Fatalf("acquire test lock = (%t, %v)", locked, err)
	}
	defer holder.Unlock()

	input, peer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer peer.Close()
	go func() {
		time.Sleep(25 * time.Millisecond)
		_ = peer.Close()
	}()

	err = waitForReceiveLock(waiter, bufio.NewReader(input), input)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("waitForReceiveLock() error = %v, want closed SSH input", err)
	}
}

func TestWaitForReceiveLockAcquiresAfterRelease(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "target.lock")
	holder, waiter := flock.New(lockPath), flock.New(lockPath)
	locked, err := holder.TryLock()
	if err != nil || !locked {
		t.Fatalf("acquire test lock = (%t, %v)", locked, err)
	}

	input, peer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer peer.Close()
	go func() {
		time.Sleep(25 * time.Millisecond)
		_ = holder.Unlock()
	}()

	if err := waitForReceiveLock(waiter, bufio.NewReader(input), input); err != nil {
		t.Fatal(err)
	}
	if err := waiter.Unlock(); err != nil {
		t.Fatal(err)
	}
}

func TestWaitForReceivedParentAppearsAfterDelay(t *testing.T) {
	parentPath := filepath.Join(t.TempDir(), "parent-snapshot")
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = os.Mkdir(parentPath, 0o700)
	}()

	if _, err := waitForReceivedParent(parentPath, 250*time.Millisecond); err != nil {
		t.Fatalf("wait for received parent: %v", err)
	}
}

func TestReceiveRequiresExplicitEndAndSuccessfulBtrfsExit(t *testing.T) {
	tests := []struct {
		name        string
		includeEnd  bool
		btrfsStatus string
		wantSuccess bool
	}{
		{name: "explicit end after successful receive", includeEnd: true, wantSuccess: true},
		{name: "btrfs receive failure", includeEnd: true, btrfsStatus: "23"},
		{name: "connection closes before end", includeEnd: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			received, responses, receiveErr := runBinaryReceiveTest(t, test.includeEnd, test.btrfsStatus, "", nil)
			if test.wantSuccess {
				if receiveErr != nil {
					t.Fatal(receiveErr)
				}
				if len(responses) != 3 {
					t.Fatalf("got %d responses, want start, data, and completion ACK", len(responses))
				}
				last := responses[len(responses)-1]
				if !last.TransferDone || last.Error != "" || last.FrameSequence != 2 || last.TransferBytes != uint64(len("raw-btrfs-stream")) {
					t.Fatalf("completion response = %#v", last)
				}
				if string(received) != "raw-btrfs-stream" {
					t.Fatalf("received payload = %q", received)
				}
				return
			}
			if receiveErr == nil {
				t.Fatal("receive unexpectedly succeeded")
			}
			last := responses[len(responses)-1]
			if last.TransferDone || last.Error == "" {
				t.Fatalf("failure response = %#v, want explicit error without completion", last)
			}
		})
	}
}

func TestReceiveResetsByteCountBetweenSnapshots(t *testing.T) {
	temp := t.TempDir()
	targetPath := filepath.Join(temp, "target")
	if err := os.Mkdir(targetPath, 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(temp, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeBtrfs := filepath.Join(binDir, "btrfs")
	script := "#!/bin/sh\n[ \"$1\" = receive ] || exit 2\ncat >/dev/null\nmkdir -p \"$2/first-snapshot\" \"$2/second-snapshot\"\nexit 0\n"
	if err := os.WriteFile(fakeBtrfs, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	payloadOne := []byte("first-stream")
	payloadTwo := []byte("second")
	var input bytes.Buffer
	firstSnapshot := "first-snapshot"
	writeReceiveTestEnvelope(t, &input, btrfs.ToReceiverMetadata{
		Version:    btrfs.PROTO_VER,
		Snapshot:   &firstSnapshot,
		TargetPath: targetPath,
	})
	if err := btrfs.WriteTransferFrame(&input, btrfs.TransferFrame{Type: btrfs.TransferFrameData, Sequence: 1, Payload: payloadOne}); err != nil {
		t.Fatal(err)
	}
	if err := btrfs.WriteTransferFrame(&input, btrfs.TransferFrame{Type: btrfs.TransferFrameEnd, Sequence: 2}); err != nil {
		t.Fatal(err)
	}

	secondSnapshot := "second-snapshot"
	writeReceiveTestEnvelope(t, &input, btrfs.ToReceiverMetadata{
		Version:    btrfs.PROTO_VER,
		Snapshot:   &secondSnapshot,
		TargetPath: targetPath,
	})
	if err := btrfs.WriteTransferFrame(&input, btrfs.TransferFrame{Type: btrfs.TransferFrameData, Sequence: 1, Payload: payloadTwo}); err != nil {
		t.Fatal(err)
	}
	if err := btrfs.WriteTransferFrame(&input, btrfs.TransferFrame{Type: btrfs.TransferFrameEnd, Sequence: 2}); err != nil {
		t.Fatal(err)
	}

	inputReader, inputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin, oldStdout, oldStderr := os.Stdin, stdout, stderr
	os.Stdin = inputReader
	var output bytes.Buffer
	stderrOutput := bytes.NewBuffer(nil)
	stdout, stderr = &output, stderrOutput
	defer func() {
		os.Stdin, stdout, stderr = oldStdin, oldStdout, oldStderr
		_ = inputReader.Close()
		_ = inputWriter.Close()
	}()
	go func() {
		_, _ = io.Copy(inputWriter, bytes.NewReader(input.Bytes()))
		_ = inputWriter.Close()
	}()

	if receiveErr := receive(false, "", nil, nil); receiveErr != nil {
		t.Fatalf("receive two snapshots: %v; stderr: %s", receiveErr, stderrOutput.String())
	}
	responses, err := parseReceiveTestResponses(output.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(responses) != 6 {
		t.Fatalf("got %d responses, want 3 responses per snapshot", len(responses))
	}
	completionOne := responses[2]
	completionTwo := responses[5]
	if completionOne.TransferBytes != uint64(len(payloadOne)) {
		t.Fatalf("first completion bytes = %d, want %d", completionOne.TransferBytes, len(payloadOne))
	}
	if completionTwo.TransferBytes != uint64(len(payloadTwo)) {
		t.Fatalf("second completion bytes = %d, want %d", completionTwo.TransferBytes, len(payloadTwo))
	}
}

func TestReceiveDoesNotHangIfBtrfsExitsDuringFrameWrite(t *testing.T) {
	_, responses, receiveErr := runBinaryReceiveTest(
		t,
		true,
		"23",
		"#!/bin/sh\n[ \"$1\" = receive ] || exit 2\nsleep 0.1\nexit 23\n",
		make([]byte, 1<<20),
	)
	if receiveErr == nil {
		t.Fatal("receive unexpectedly succeeded after btrfs receive exited")
	}
	last := responses[len(responses)-1]
	if last.Error == "" || last.TransferDone {
		t.Fatalf("failure response = %#v, want explicit incomplete-transfer error", last)
	}
}

func runBinaryReceiveTest(
	t *testing.T,
	includeEnd bool,
	btrfsStatus string,
	customScript string,
	framePayload []byte,
) ([]byte, []btrfs.FromReceiverMetadata, error) {
	t.Helper()
	temp := t.TempDir()
	targetPath := filepath.Join(temp, "target")
	if err := os.Mkdir(targetPath, 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(temp, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	receivedPath := filepath.Join(temp, "received-stream")
	fakeBtrfs := filepath.Join(binDir, "btrfs")
	script := "#!/bin/sh\n[ \"$1\" = receive ] || exit 2\ncat > \"$BTRFS_TEST_RECEIVED\"\nmkdir -p \"$2/test-snapshot\"\nexit \"$BTRFS_TEST_EXIT\"\n"
	if customScript != "" {
		script = customScript
	}
	if err := os.WriteFile(fakeBtrfs, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BTRFS_TEST_RECEIVED", receivedPath)
	if btrfsStatus == "" {
		btrfsStatus = "0"
	}
	t.Setenv("BTRFS_TEST_EXIT", btrfsStatus)

	var input bytes.Buffer
	snapshotName := "test-snapshot"
	writeReceiveTestEnvelope(t, &input, btrfs.ToReceiverMetadata{
		Version:    btrfs.PROTO_VER,
		Snapshot:   &snapshotName,
		TargetPath: targetPath,
	})
	if framePayload == nil {
		framePayload = []byte("raw-btrfs-stream")
	}
	if err := btrfs.WriteTransferFrame(&input, btrfs.TransferFrame{
		Type:     btrfs.TransferFrameData,
		Sequence: 1,
		Payload:  framePayload,
	}); err != nil {
		t.Fatal(err)
	}
	if includeEnd {
		if err := btrfs.WriteTransferFrame(&input, btrfs.TransferFrame{
			Type:     btrfs.TransferFrameEnd,
			Sequence: 2,
		}); err != nil {
			t.Fatal(err)
		}
	}

	inputReader, inputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin, oldStdout, oldStderr := os.Stdin, stdout, stderr
	os.Stdin = inputReader
	var output, errorOutput bytes.Buffer
	stdout, stderr = &output, &errorOutput
	defer func() {
		os.Stdin, stdout, stderr = oldStdin, oldStdout, oldStderr
		_ = inputReader.Close()
		_ = inputWriter.Close()
	}()
	writeDone := make(chan error, 1)
	go func() {
		_, writeErr := io.Copy(inputWriter, bytes.NewReader(input.Bytes()))
		closeErr := inputWriter.Close()
		writeDone <- errors.Join(writeErr, closeErr)
	}()

	receiveErr := receive(false, "", nil, nil)
	if err := <-writeDone; err != nil {
		t.Fatalf("write receive input: %v", err)
	}
	_ = inputReader.Close()
	responses, parseErr := parseReceiveTestResponses(output.Bytes())
	if parseErr != nil {
		t.Fatalf("parse receiver responses: %v; stderr: %s", parseErr, errorOutput.String())
	}
	received, err := os.ReadFile(receivedPath)
	if err != nil && includeEnd && receiveErr == nil {
		t.Fatal(err)
	}
	return received, responses, receiveErr
}

func writeReceiveTestEnvelope(t *testing.T, output io.Writer, metadata btrfs.ToReceiverMetadata) {
	t.Helper()
	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(output, btrfs.ReceiveEnvelopeMagic); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(output, binary.LittleEndian, uint32(len(data))); err != nil {
		t.Fatal(err)
	}
	if _, err := output.Write(data); err != nil {
		t.Fatal(err)
	}
}

func parseReceiveTestResponses(data []byte) ([]btrfs.FromReceiverMetadata, error) {
	reader := bytes.NewReader(data)
	var responses []btrfs.FromReceiverMetadata
	for reader.Len() > 0 {
		magic := make([]byte, len(btrfs.ResponseEnvelopeMagic))
		if _, err := io.ReadFull(reader, magic); err != nil {
			return nil, err
		}
		if string(magic) != btrfs.ResponseEnvelopeMagic {
			return nil, fmt.Errorf("unexpected response magic %q", magic)
		}
		var length uint32
		if err := binary.Read(reader, binary.LittleEndian, &length); err != nil {
			return nil, err
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return nil, err
		}
		var response btrfs.FromReceiverMetadata
		if err := json.Unmarshal(payload, &response); err != nil {
			return nil, err
		}
		responses = append(responses, response)
	}
	return responses, nil
}
