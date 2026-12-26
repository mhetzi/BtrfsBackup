package filetransfer

import (
	"encoding/binary"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
)

type BinaryReceiver struct {
	expectedFrameSequence  uint64
	binaryTransferActive   bool
	binaryTransferReceived uint64
	write_stream           io.Writer
	read_stram             io.Reader
	benchmarkExpected      uint64
	benchmarkReceived      uint64
	benchmarkActive        bool
	remote_stream          io.Writer
}

func NewBinaryReceiver(read io.Reader, write io.Writer, remote io.Writer) *BinaryReceiver {
	return &BinaryReceiver{
		expectedFrameSequence:  0,
		binaryTransferActive:   false,
		binaryTransferReceived: 0,
		write_stream:           write,
		read_stram:             read,
		benchmarkExpected:      0,
		benchmarkReceived:      0,
		benchmarkActive:        false,
		remote_stream:          remote,
	}
}

func (r *BinaryReceiver) SetToBenchmark(size uint64) {
	r.binaryTransferActive = true
	r.benchmarkActive = true
	r.benchmarkExpected = size
	r.expectedFrameSequence = 1
	r.benchmarkReceived = 0
	r.binaryTransferReceived = 0
}

func (r *BinaryReceiver) SetToTransfer() {
	r.binaryTransferActive = true
	r.binaryTransferReceived = 0
	r.expectedFrameSequence = 1
}

func (r *BinaryReceiver) Process() (FrameSequence uint64, ReceiveWritten int, TransferDone bool, TransferBytes uint64, err error) {
	ReceiveWritten = 0
	TransferDone = false
	FrameSequence = 0
	err = nil

	frame, err := ReadTransferFrame(r.read_stram)
	if err != nil {
		return
	}

	toSend := TransferFrame{
		Type:     TransferFrameResponse,
		Sequence: frame.Sequence,
	}

	FrameSequence = frame.Sequence
	if frame.Sequence != r.expectedFrameSequence {
		return FrameSequence, 0, false, r.binaryTransferReceived, fmt.Errorf(
			"unexpected transfer frame sequence %d, expected %d",
			frame.Sequence,
			r.expectedFrameSequence,
		)
	}

	switch frame.Type {
	case TransferFrameData:
		if r.benchmarkActive {
			if r.benchmarkReceived > r.benchmarkExpected ||
				uint64(len(frame.Payload)) > r.benchmarkExpected-r.benchmarkReceived {
				err = fmt.Errorf("benchmark data exceeds declared size %d", r.benchmarkExpected)
			} else {
				r.benchmarkReceived += uint64(len(frame.Payload))
				r.binaryTransferReceived += uint64(len(frame.Payload))
				ReceiveWritten = len(frame.Payload)
				toSend.Payload = binary.BigEndian.AppendUint64(toSend.Payload, uint64(ReceiveWritten))
			}
		} else if r.write_stream == nil {
			err = fmt.Errorf("received binary data without an active snapshot receive")
		} else if ^uint64(0)-r.binaryTransferReceived < uint64(len(frame.Payload)) {
			err = fmt.Errorf("binary transfer byte count overflow")
		} else {
			var written int
			written, err = r.write_stream.Write(frame.Payload)
			ReceiveWritten = written
			if err == nil && written != len(frame.Payload) {
				err = io.ErrShortWrite
			}
			if err == nil {
				r.binaryTransferReceived += uint64(written)
			}
			toSend.Payload = binary.BigEndian.AppendUint64(toSend.Payload, uint64(ReceiveWritten))
		}
		if err != nil {
			toSend.Type = TransferFrameErr
			WriteTransferFrame(r.remote_stream, toSend)
			return
		}
		if r.expectedFrameSequence == ^uint64(0) {
			err = fmt.Errorf("transfer frame sequence exhausted")
			toSend.Type = TransferFrameErr
			WriteTransferFrame(r.remote_stream, toSend)
			return
		}
		r.expectedFrameSequence++
	case TransferFrameEnd:
		stdio.OutPrintf("BR: Ending Binary Transfer!\n")
		if r.benchmarkActive {
			if r.benchmarkReceived != r.benchmarkExpected {
				err = fmt.Errorf(
					"benchmark received %d bytes, expected %d",
					r.benchmarkReceived,
					r.benchmarkExpected,
				)
			}
		} else if r.write_stream == nil {
			err = fmt.Errorf("received transfer end without an active snapshot receive")
		} else {
			r.binaryTransferActive = false
		}
		r.expectedFrameSequence++
		TransferDone = true
		TransferBytes = r.binaryTransferReceived
		r.binaryTransferActive = false
		r.benchmarkActive = false
		toSend.Type = TransferFrameEnd
	}
	stdio.OutPrintf("BR: Write Transfer Frame %v\n", toSend)
	WriteTransferFrame(r.remote_stream, toSend)
	return
}
