package filetransfer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestBinarySenderBufferHasReadLength(t *testing.T) {
	sender := NewBinarySender(io.Discard, strings.NewReader("snapshot"), strings.NewReader(""), 8, 4)
	if len(sender.buffer) != 4 {
		t.Fatalf("sender buffer length = %d, want 4", len(sender.buffer))
	}
	read, final, err := readTransferChunk(sender.read_stream, sender.buffer)
	if err != nil || final || read != 4 || string(sender.buffer[:read]) != "snap" {
		t.Fatalf("first read = (%d, %t, %v), bytes %q", read, final, err, sender.buffer[:read])
	}
}

func TestTransferFrameRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	want := TransferFrame{
		Type:     TransferFrameData,
		Sequence: 7,
		Payload:  []byte{0, 1, 2, 255},
	}
	if err := WriteTransferFrame(&wire, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadTransferFrame(&wire)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != want.Type || got.Sequence != want.Sequence || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("frame = %#v, want %#v", got, want)
	}
}

func TestReadTransferFrameRejectsTruncatedEnd(t *testing.T) {
	var wire bytes.Buffer
	if err := WriteTransferFrame(&wire, TransferFrame{Type: TransferFrameData, Sequence: 1, Payload: []byte("payload")}); err != nil {
		t.Fatal(err)
	}
	data := wire.Bytes()[:wire.Len()-2]
	if _, err := ReadTransferFrame(bytes.NewReader(data)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("ReadTransferFrame() error = %v, want unexpected EOF", err)
	}
}

func TestReadTransferFrameRejectsInvalidLengths(t *testing.T) {
	tests := []struct {
		name  string
		frame TransferFrame
	}{
		{name: "empty data", frame: TransferFrame{Type: TransferFrameData, Sequence: 1}},
		{name: "nonempty end", frame: TransferFrame{Type: TransferFrameEnd, Sequence: 1, Payload: []byte("unexpected")}},
		{name: "unknown type", frame: TransferFrame{Type: 99, Sequence: 1}},
		{name: "zero sequence", frame: TransferFrame{Type: TransferFrameEnd}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var wire bytes.Buffer
			if err := WriteTransferFrame(&wire, test.frame); err == nil {
				t.Fatal("WriteTransferFrame() unexpectedly succeeded")
			}
		})
	}
}

func TestReadTransferFrameRejectsOversizedPayloadBeforeAllocation(t *testing.T) {
	var header [transferFrameHeaderSize]byte
	copy(header[:4], transferFrameMagic)
	header[4] = TransferFrameData
	binary.BigEndian.PutUint64(header[8:16], 1)
	binary.BigEndian.PutUint32(header[16:20], MaxTransferFrameSize+1)

	_, err := ReadTransferFrame(bytes.NewReader(header[:]))
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte(fmt.Sprintf("exceeds limit %d", MaxTransferFrameSize))) {
		t.Fatalf("ReadTransferFrame() error = %v, want oversized payload rejection", err)
	}
}

func TestBinaryReceiverRejectsUnexpectedSequenceWithoutWriting(t *testing.T) {
	var wire bytes.Buffer
	if err := WriteTransferFrame(&wire, TransferFrame{
		Type:     TransferFrameData,
		Sequence: 2,
		Payload:  []byte("payload"),
	}); err != nil {
		t.Fatal(err)
	}

	var received bytes.Buffer
	receiver := NewBinaryReceiver(bytes.NewReader(wire.Bytes()), &received, io.Discard)
	receiver.SetToTransfer()
	sequence, written, done, total, err := receiver.Process()
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("unexpected transfer frame sequence 2, expected 1")) {
		t.Fatalf("Process() error = %v", err)
	}
	if sequence != 2 || written != 0 || done || total != 0 {
		t.Fatalf("Process() = (%d, %d, %t, %d), want rejected frame 2", sequence, written, done, total)
	}
	if received.Len() != 0 {
		t.Fatalf("unexpected sequence wrote %d payload bytes", received.Len())
	}
}

func TestBinaryReceiverProcessesTwoFramesAndCompletion(t *testing.T) {
	var wire bytes.Buffer
	for _, frame := range []TransferFrame{
		{Type: TransferFrameData, Sequence: 1, Payload: []byte("first")},
		{Type: TransferFrameData, Sequence: 2, Payload: []byte("second")},
		{Type: TransferFrameEnd, Sequence: 3},
	} {
		if err := WriteTransferFrame(&wire, frame); err != nil {
			t.Fatal(err)
		}
	}

	var received bytes.Buffer
	receiver := NewBinaryReceiver(bytes.NewReader(wire.Bytes()), &received, io.Discard)
	receiver.SetToTransfer()

	for index, wantSequence := range []uint64{1, 2, 3} {
		sequence, written, done, total, err := receiver.Process()
		if err != nil {
			t.Fatalf("frame %d: %v", index+1, err)
		}
		if sequence != wantSequence {
			t.Fatalf("frame %d sequence = %d, want %d", index+1, sequence, wantSequence)
		}
		if index < 2 {
			if done || written == 0 {
				t.Fatalf("data frame %d: written=%d done=%t", index+1, written, done)
			}
			continue
		}
		if !done || total != 11 {
			t.Fatalf("completion: done=%t bytes=%d, want 11", done, total)
		}
	}

	if got := received.String(); got != "firstsecond" {
		t.Fatalf("received payload = %q", got)
	}
}
