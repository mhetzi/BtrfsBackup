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
type DeletedFunc func(Path string, lastProgress *time.Time, start time.Time, found uint64)

type BtrfsCounter struct {
	changed        uint64
	hostSpawn      bool
	stream         io.Reader
	stdout         io.Writer
	stderr         io.Writer
	printer        CounterPrinter
	parent_context context.Context
	ctx            context.Context
	cmd            exec.Cmd
}

func NewCounter(stdout, stderr io.Writer, hostSpawn bool, ctx context.Context) *BtrfsCounter {
	return &BtrfsCounter{stdout: stdout, stderr: stderr, hostSpawn: hostSpawn, parent_context: ctx}
}

func (this *BtrfsCounter) SetPrinter(printer CounterPrinter) {
	this.printer = printer
	if printer == nil {
		this.printer = this.progressPrinter
	}
}

/*
Start btrfs send subprocess, to generate the diff between parent and snapshot

parent The Parent snapshot
snapshot The current snapshot
sendArgs Custom arguments to give btrfs send
*/
func (this *BtrfsCounter) Start(parent string, snapshot string, sendArgs []string) error {
	command, err := this.BtrfsSendCommand(parent, snapshot, sendArgs)
	if err != nil {
		return fmt.Errorf("create btrfs send command: %w", err)
	}
	command.Stderr = this.stderr
	if err := command.Start(); err != nil {
		return fmt.Errorf("start btrfs diff: %w", err)
	}
	this.cmd = *command
	return nil
}

func (this *BtrfsCounter) Abort() {
	_ = this.cmd.Process.Kill()
	_ = this.cmd.Wait()
}

func (this *BtrfsCounter) Wait() error {
	return this.cmd.Wait()
}

/*
Generate the btrfs send command, to generate the diff between parent and snapshot

parent The Parent snapshot
snapshot The current snapshot
sendArgs Custom arguments to give btrfs send
*/
func (this *BtrfsCounter) BtrfsSendCommand(parent string, snapshot string, sendArgs []string) (*exec.Cmd, error) {
	arguments := []string{"send", "--no-data"}

	if parent != "" {
		arguments = append(arguments, "-p", parent)
	}
	arguments = append(arguments, snapshot)
	if sendArgs != nil {
		arguments = append(arguments, sendArgs...)
	}

	var command *exec.Cmd = exec.CommandContext(this.parent_context, "btrfs", arguments...)
	if this.hostSpawn {
		command = exec.CommandContext(this.parent_context, "host-spawn", append([]string{"-no-pty", "btrfs"}, arguments...)...)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("create btrfs diff pipe: %w", err)
	}
	this.stream = stdout
	return command, nil
}

func (this *BtrfsCounter) CountChangedBytes() (uint64, error) {
	return this.countChangedBytesWithProgress(this.printer)
}

/*
Get all Files that got deleted between parent and snapshot specified in BtrfsSendArgument
*/
func (this *BtrfsCounter) GetDeletedFiles(deleted DeletedFunc) (paths []string, err error) {
	paths = make([]string, 0, 100)
	start := time.Now()
	lastProgress := time.Time{}
	var foundCount uint64 = 0

	var reader *BtrfsReader
	reader, err = NewBtrfsReader(this.stream)
	if err != nil {
		return
	}
	for {
		var command *Command
		command, err = reader.Next()
		if errors.Is(err, io.EOF) {
			err = nil
			return
		}
		if err != nil {
			return
		}
		switch command.Header.Type {
		case CmdUnlink, CmdRmdir:
			data, found := command.Attribute(AttrPath)
			if found {
				foundCount++
				s := string(data)
				paths = append(paths, s)
				if deleted != nil {
					deleted(s, &lastProgress, start, foundCount)
				}
			}
		}
	}
}

func (this *BtrfsCounter) countChangedBytesWithProgress(progress CounterPrinter) (uint64, error) {
	start := time.Now()
	lastProgress := time.Time{}
	reader, err := NewBtrfsReader(this.stream)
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

func (this *BtrfsCounter) progressPrinter(bytes uint64, lastProgress *time.Time, start time.Time) {
	now := time.Now()
	if !lastProgress.IsZero() && now.Sub(*lastProgress) < time.Second {
		return
	}
	*lastProgress = now
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.001 {
		return
	}
	fmt.Fprintf(this.stdout, "Progress: %s, speed %s/s\n", FormatBytes(bytes), FormatBytes(uint64(float64(bytes)/elapsed)))
}

func (this *BtrfsCounter) StartCounting(sendArgs []string) (uint64, error) {
	command, err := this.BtrfsSendCommand("", "", sendArgs)
	if err != nil {
		return 0, fmt.Errorf("create btrfs send command: %w", err)
	}
	command.Stderr = this.stderr

	if err := command.Start(); err != nil {
		return 0, fmt.Errorf("start btrfs send: %w", err)
	}

	start := time.Now()
	changed, parseErr := this.countChangedBytesWithProgress(this.progressPrinter)
	if parseErr == nil {
		elapsed := time.Since(start).Seconds()
		if elapsed < 0.001 {
			elapsed = 0.001
		}
		fmt.Fprintf(this.stdout, "Progress: %s, speed %s/s\n", FormatBytes(changed), FormatBytes(uint64(float64(changed)/elapsed)))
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
