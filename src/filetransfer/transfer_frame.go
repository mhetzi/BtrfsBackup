package filetransfer

import (
	"encoding/binary"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
)

const (
	transferFrameMagic      = "BBF1"
	transferFrameHeaderSize = 20
	// MaxTransferFrameSize limits each binary payload to 8 MiB.
	MaxTransferFrameSize = 8 << 20
	// TransferFrameData carries raw Btrfs stream bytes.
	TransferFrameData byte = 1
	// TransferFrameEnd explicitly terminates a transfer.
	TransferFrameEnd byte = 2
	// TransferFrameResponse from Receiver
	TransferFrameResponse byte = 3
	TransferFrameErr      byte = 4
)

// TransferFrame is a sequenced binary frame sent during an active transfer.
type TransferFrame struct {
	Type     byte
	Sequence uint64
	Payload  []byte
}

// WriteTransferFrame writes one validated binary transfer frame.
func WriteTransferFrame(output io.Writer, frame TransferFrame) error {
	if frame.Sequence == 0 {
		return fmt.Errorf("transfer frame sequence must be nonzero")
	}
	if err := validateTransferFrame(frame.Type, len(frame.Payload)); err != nil {
		return err
	}

	var header [transferFrameHeaderSize]byte
	copy(header[:4], transferFrameMagic)
	header[4] = frame.Type
	binary.BigEndian.PutUint64(header[8:16], frame.Sequence)
	binary.BigEndian.PutUint32(header[16:20], uint32(len(frame.Payload)))
	if err := writeAll(output, header[:]); err != nil {
		return fmt.Errorf("write transfer frame header: %w", err)
	}
	if err := writeAll(output, frame.Payload); err != nil {
		return fmt.Errorf("write transfer frame payload: %w", err)
	}
	return nil
}

// ReadTransferFrame reads one frame and rejects invalid or oversized frames.
func ReadTransferFrame(input io.Reader) (TransferFrame, error) {
	var header [transferFrameHeaderSize]byte
	if _, err := io.ReadFull(input, header[:]); err != nil {
		return TransferFrame{}, fmt.Errorf("Bin: read transfer frame header: %w", err)
	}
	if string(header[:4]) != transferFrameMagic {
		return TransferFrame{}, fmt.Errorf("Bin: invalid transfer frame magic %q", header[:4])
	}
	if header[5] != 0 || header[6] != 0 || header[7] != 0 {
		return TransferFrame{}, fmt.Errorf("Bin: transfer frame reserved bytes must be zero")
	}

	frame := TransferFrame{
		Type:     header[4],
		Sequence: binary.BigEndian.Uint64(header[8:16]),
	}
	payloadLength := binary.BigEndian.Uint32(header[16:20])
	if frame.Sequence == 0 {
		return TransferFrame{}, fmt.Errorf("transfer frame sequence must be nonzero")
	}
	if payloadLength > MaxTransferFrameSize {
		return TransferFrame{}, fmt.Errorf("transfer frame payload length %d exceeds limit %d", payloadLength, MaxTransferFrameSize)
	}
	if err := validateTransferFrame(frame.Type, int(payloadLength)); err != nil {
		return TransferFrame{}, err
	}
	if payloadLength > 0 {
		frame.Payload = make([]byte, int(payloadLength))
		if _, err := io.ReadFull(input, frame.Payload); err != nil {
			return TransferFrame{}, fmt.Errorf("read transfer frame payload: %w", err)
		}
	}
	return frame, nil
}

func validateTransferFrame(frameType byte, payloadLength int) error {
	switch frameType {
	case TransferFrameData:
		if payloadLength == 0 || payloadLength > MaxTransferFrameSize {
			return fmt.Errorf("invalid transfer data frame length %d", payloadLength)
		}
	case TransferFrameEnd, TransferFrameResponse:
		if payloadLength != 0 {
			return fmt.Errorf("transfer end frame must be empty")
		}
	default:
		return fmt.Errorf("unknown transfer frame type %d", frameType)
	}
	return nil
}

func writeAll(output io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := output.Write(data)
		if err != nil {
			return err
		}
		if n < 0 || n > len(data) {
			return fmt.Errorf("writer returned invalid byte count %d", n)
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func SendEndFrame(sequence uint64, writer io.Writer, reader io.Reader, expectedBytes uint64) error {
	stdio.OutPrintf("Sending endframe! After %v Bytes.\n", expectedBytes)
	if err := WriteTransferFrame(writer, TransferFrame{
		Type:     TransferFrameEnd,
		Sequence: sequence,
	}); err != nil {
		return err
	}
	retry := true
	var response TransferFrame

	for {
		var err error = nil
		response, err = ReadTransferFrame(reader)
		if err != nil {
			return err
		}
		if response.Sequence != sequence {
			if retry {
				retry = false
				continue
			}
			return fmt.Errorf("receiver acknowledged end frame %d, expected %d", response.Sequence, sequence)
		}
		break
	}
	if response.Type != TransferFrameEnd {
		return fmt.Errorf("receiver did not confirm successful transfer completion")
	}
	transferBytes := binary.BigEndian.Uint64(response.Payload)
	if transferBytes != expectedBytes {
		return fmt.Errorf("receiver completed %d bytes, sender sent %d", transferBytes, expectedBytes)
	}
	return nil
}
