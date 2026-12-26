package filetransfer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
	"os"
)

var remote_error = errors.New("Remote has error")

func IsRemoteErrorError(toTest error) bool {
	return errors.Is(toTest, remote_error)
}

type BinarySender struct {
	frameSequence uint64
	write_stream  io.Writer
	read_stream   io.Reader
	remote_stream io.Reader
	full_size     int64
	buffer        []byte
	Sent          int64

	readFile *os.File
}

func NewBinarySender(w io.Writer, r io.Reader, remote io.Reader, size int64, blockSize uint64) *BinarySender {
	return &BinarySender{
		frameSequence: 1,
		write_stream:  w,
		read_stream:   r,
		full_size:     size,
		remote_stream: remote,
		buffer:        make([]byte, 0, blockSize),
	}
}

func NewFileBinarySender(w io.Writer, remote io.Reader, filePath string, blockSize uint64) (sender *BinarySender, err error) {
	sender = nil

	f, err := os.Open(filePath)
	if err != nil {
		return
	}

	fi, err := os.Lstat(filePath)
	if err != nil {
		return
	}

	sender = &BinarySender{
		frameSequence: 1,
		write_stream:  w,
		read_stream:   f,
		readFile:      f,
		full_size:     fi.Size(),
		remote_stream: remote,
		buffer:        make([]byte, 0, blockSize),
	}
	return
}

func (s *BinarySender) Close() error {
	if s.readFile != nil {
		return s.readFile.Close()
	}
	return nil
}

func readTransferChunk(reader io.Reader, buffer []byte) (int, bool, error) {
	n, err := io.ReadFull(reader, buffer)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return n, true, nil
	}
	return n, false, err
}

func (s *BinarySender) Benchmark(payload []byte, blockSize int) error {
	s.frameSequence = 1
	for s.Sent < s.full_size {
		//fmt.Fprintf(os.Stderr, "\r\033[K%d / %d", s.Sent, s.full_size)
		chunkSize := uint64(blockSize)
		if remaining := uint64(s.full_size) - uint64(s.Sent); remaining < chunkSize {
			chunkSize = remaining
		}

		err := WriteTransferFrame(s.write_stream, TransferFrame{
			Type:     TransferFrameData,
			Sequence: s.frameSequence,
			Payload:  payload[:int(chunkSize)],
		})
		if err != nil {
			return err
		}
		s.Sent = s.Sent + int64(chunkSize)
		s.frameSequence++

		retry := true
		var response TransferFrame

		for {
			stdio.OutPrintf("Read response...\n")
			response, err = ReadTransferFrame(s.remote_stream)
			fmt.Fprintf(os.Stderr, "%d / %d Response: %v Err: %v\n", s.Sent, s.full_size, response, err)
			if err != nil {
				break
			}
			if response.Sequence != s.frameSequence {
				if retry {
					retry = false
					continue
				}
				err = fmt.Errorf(
					"receiver acknowledged frame %d, expected %d; sender and receiver binaries may use incompatible transfer protocols",
					response.Sequence,
					s.frameSequence,
				)
			}
			if response.Type == TransferFrameEnd {
				return err
			}
			break
		}
	}

	if err := s.SendEndFrame(); err != nil {
		return err
	}

	response, err := ReadTransferFrame(s.remote_stream)
	if response.Type != TransferFrameEnd {
		stdio.ErrPrintf("Didnt get end for my end :( err: %v", err)
		return remote_error
	}

	return nil
}

func (s *BinarySender) SendFrame() (final bool, err error) {
	read, final, err := readTransferChunk(s.read_stream, s.buffer)

	err = WriteTransferFrame(s.write_stream, TransferFrame{
		Type:     TransferFrameData,
		Sequence: s.frameSequence,
		Payload:  s.buffer[:read],
	})
	if err != nil {
		return
	}

	retry := true
	var response TransferFrame

	for {
		response, err = ReadTransferFrame(s.remote_stream)
		if err != nil {
			return
		}
		if response.Sequence != s.frameSequence {
			if retry {
				retry = false
				continue
			}
			err = fmt.Errorf(
				"receiver acknowledged frame %d, expected %d; sender and receiver binaries may use incompatible transfer protocols",
				response.Sequence,
				s.frameSequence,
			)
		}
		break
	}

	switch response.Type {
	case TransferFrameErr:
		stdio.OutPrintf("Got Error from remote!\n")
		err = remote_error
		return
	case TransferFrameEnd:
		stdio.OutPrintf("Got Endframe from remote!\n")
		final = true
		return
	}

	ReceiveWritten := binary.BigEndian.Uint64(response.Payload)
	if ReceiveWritten != uint64(read) {
		err = fmt.Errorf("receiver accepted %d bytes for frame %d, expected %d", ReceiveWritten, response.Sequence, read)
		return
	}

	s.Sent = s.Sent + int64(ReceiveWritten)

	stdio.OutPrintf("sendDataFrame() Sent %d Bytes with framesequence: %d\n", read, s.frameSequence)
	return
}

func (s *BinarySender) SendEndFrame() error {
	return SendEndFrame(s.frameSequence, s.write_stream, s.remote_stream, uint64(s.Sent))
}
