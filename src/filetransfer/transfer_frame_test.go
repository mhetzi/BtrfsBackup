package filetransfer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"testing"
)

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
