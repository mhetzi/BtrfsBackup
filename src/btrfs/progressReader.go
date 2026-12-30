package btrfs

import (
	"bufio"
	"io"
	"os"
	"time"
)

type ProgressReaderCallback func(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int)

type ProgressReader struct {
	reader   *bufio.Reader
	total    uint64
	sent     uint64
	start    time.Time
	last     time.Time
	progress ProgressReaderCallback
}

func NewProgressReader(stream io.Reader, total uint64, progress ProgressReaderCallback) *ProgressReader {
	pagesize := os.Getpagesize()
	reader := bufio.NewReaderSize(stream, pagesize*2)
	return &ProgressReader{
		reader:   reader,
		total:    total,
		start:    time.Now(),
		progress: progress,
	}
}

func (reader *ProgressReader) CallProgress(err error) {
	now := time.Now()
	if reader.progress != nil && (reader.last.IsZero() || now.Sub(reader.last) >= time.Second || err == io.EOF) {
		reader.last = now
		reader.progress(reader.sent, reader.total, now.Sub(reader.start), reader.reader.Buffered(), reader.reader.Size())
	}
}

func (reader *ProgressReader) Read(buffer []byte) (int, error) {
	count, err := reader.reader.Read(buffer)
	reader.sent += uint64(count)
	reader.CallProgress(err)
	return count, err
}

func (reader *ProgressReader) GetTotalSentBytes() uint64 {
	return reader.sent
}

type ProgressWriter struct {
	writer   *bufio.Writer
	total    uint64
	sent     uint64
	start    time.Time
	last     time.Time
	progress ProgressReaderCallback
}

func NewProgressWriter(writer io.Writer, total uint64, progress ProgressReaderCallback) *ProgressWriter {
	reader := bufio.NewWriter(writer)
	return &ProgressWriter{
		writer:   reader,
		total:    total,
		start:    time.Now(),
		progress: progress,
	}
}

func (writer *ProgressWriter) CallProgress(err error) {
	now := time.Now()
	if writer.progress != nil && (writer.last.IsZero() || now.Sub(writer.last) >= time.Second || err == io.EOF) {
		writer.last = now
		writer.progress(writer.sent, writer.total, now.Sub(writer.start), writer.writer.Buffered(), writer.writer.Size())
	}
}

func (writer *ProgressWriter) Write(buffer []byte) (int, error) {
	count, err := writer.writer.Write(buffer)
	writer.sent += uint64(count)
	writer.CallProgress(err)
	return count, err
}

func (writer *ProgressWriter) GetTotalSentBytes() uint64 {
	return writer.sent
}
