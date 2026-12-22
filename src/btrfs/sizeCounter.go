package btrfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"
)

type SendProgressCallback func(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int)
type CounterPrinter func(bytes uint64, lastProgress *time.Time, start time.Time)

type BtrfsCounter struct {
	changed        uint64
	hostSpawn      bool
	stream         io.Reader
	stdout         io.Writer
	stderr         io.Writer
	printer        CounterPrinter
	parent_context context.Context
}

func NewCounter(stdout, stderr io.Writer, hostSpawn bool, ctx context.Context) *BtrfsCounter {
	return &BtrfsCounter{stdout: stdout, stderr: stderr, hostSpawn: hostSpawn, parent_context: ctx}
}

func (counter *BtrfsCounter) SetPrinter(printer CounterPrinter) {
	counter.printer = printer
	if printer == nil {
		counter.printer = counter.progressPrinter
	}
}

func (counter *BtrfsCounter) BtrfsSendCommand(sendArgs []string) (*exec.Cmd, error) {
	arguments := append([]string{"send", "--no-data"}, sendArgs...)
	var command *exec.Cmd = exec.CommandContext(counter.parent_context, "btrfs", arguments...)
	if counter.hostSpawn {
		command = exec.CommandContext(counter.parent_context, "host-spawn", append([]string{"-no-pty", "btrfs"}, arguments...)...)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("create btrfs diff pipe: %w", err)
	}
	counter.stream = stdout
	return command, nil
}

func (counter *BtrfsCounter) CountChangedBytes() (uint64, error) {
	return counter.countChangedBytesWithProgress(counter.printer)
}

func (counter *BtrfsCounter) countChangedBytesWithProgress(progress CounterPrinter) (uint64, error) {
	start := time.Now()
	lastProgress := time.Time{}
	reader, err := NewBtrfsReader(counter.stream)
	if err != nil {
		return 0, err
	}
	var extentBytes, writeBytes uint64
	for {
		command, err := reader.Next()
		if errors.Is(err, io.EOF) {
			if extentBytes != 0 {
				return extentBytes, nil
			}
			return writeBytes, nil
		}
		if err != nil {
			return 0, err
		}
		switch command.Header.Type {
		case CmdUpdateExtent:
			size, err := command.Uint64(AttrSize)
			if err != nil {
				return 0, err
			}
			if ^uint64(0)-extentBytes < size {
				return 0, errors.New("changed byte count overflow")
			}
			extentBytes += size
			if progress != nil {
				progress(extentBytes, &lastProgress, start)
			}
		case CmdWrite:
			data, err := command.Bytes(AttrData)
			if err != nil {
				return 0, err
			}
			if ^uint64(0)-writeBytes < uint64(len(data)) {
				return 0, errors.New("changed byte count overflow")
			}
			writeBytes += uint64(len(data))
			if progress != nil {
				progress(extentBytes, &lastProgress, start)
			}
		}
	}
}

func FormatBytes(value uint64) string {
	const unit = uint64(1024)
	gb := value / (unit * unit * unit)
	value %= unit * unit * unit
	mb := value / (unit * unit)
	value %= unit * unit
	kb := value / unit
	bytes := value % unit
	if gb != 0 {
		return fmt.Sprintf("%d.%s GB", gb, formatByteRemainder(mb))
	}
	if mb != 0 {
		return fmt.Sprintf("%d.%s MB", mb, formatByteRemainder(kb))
	}
	if kb != 0 {
		return fmt.Sprintf("%d.%s KB", kb, formatByteRemainder(bytes))
	}
	return fmt.Sprintf("%d B", bytes)
}

func formatByteRemainder(value uint64) string {
	if value == 0 {
		return "0"
	}
	return fmt.Sprintf("%03d", value)
}

func (counter *BtrfsCounter) progressPrinter(bytes uint64, lastProgress *time.Time, start time.Time) {
	now := time.Now()
	if !lastProgress.IsZero() && now.Sub(*lastProgress) < time.Second {
		return
	}
	*lastProgress = now
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.001 {
		return
	}
	fmt.Fprintf(counter.stdout, "Progress: %s, speed %s/s\n", FormatBytes(bytes), FormatBytes(uint64(float64(bytes)/elapsed)))
}

func (counter *BtrfsCounter) StartCounting(sendArgs []string) (uint64, error) {
	command, err := counter.BtrfsSendCommand(sendArgs)
	if err != nil {
		return 0, fmt.Errorf("create btrfs send command: %w", err)
	}
	command.Stderr = counter.stderr

	if err := command.Start(); err != nil {
		return 0, fmt.Errorf("start btrfs send: %w", err)
	}

	start := time.Now()
	changed, parseErr := counter.countChangedBytesWithProgress(counter.progressPrinter)
	if parseErr == nil {
		elapsed := time.Since(start).Seconds()
		if elapsed < 0.001 {
			elapsed = 0.001
		}
		fmt.Fprintf(counter.stdout, "Progress: %s, speed %s/s\n", FormatBytes(changed), FormatBytes(uint64(float64(changed)/elapsed)))
	}
	if parseErr != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		return 0, fmt.Errorf("parse btrfs send: %w", parseErr)
	}
	waitErr := command.Wait()
	if waitErr != nil {
		return 0, fmt.Errorf("btrfs send: %w", waitErr)
	}
	return changed, nil
}
