package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

func btrfsSendCommand(hostSpawn bool, sendArgs []string) *exec.Cmd {
	arguments := append([]string{"send", "--no-data"}, sendArgs...)
	if hostSpawn {
		return exec.Command("host-spawn", append([]string{"-no-pty", "btrfs"}, arguments...)...)
	}
	return exec.Command("btrfs", arguments...)
}

func countChangedBytes(stream io.Reader) (uint64, error) {
	return countChangedBytesWithProgress(stream, progressPrinter)
}

func countChangedBytesWithProgress(stream io.Reader, progress func(uint64, *time.Time, time.Time)) (uint64, error) {
	start := time.Now()
	lastProgress := time.Time{}
	reader, err := NewBtrfsReader(stream)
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

func formatBytes(value uint64) string {
	const unit = uint64(1024)
	gb := value / (unit * unit * unit)
	value %= unit * unit * unit
	mb := value / (unit * unit)
	value %= unit * unit
	kb := value / unit
	bytes := value % unit
	if gb != 0 {
		return fmt.Sprintf("%d.%d GB", gb, mb)
	}
	if mb != 0 {
		return fmt.Sprintf("%d.%d MB", mb, kb)
	}
	if kb != 0 {
		return fmt.Sprintf("%d.%d KB", kb, bytes)
	}
	return fmt.Sprintf("%d B", bytes)
}

func progressPrinter(bytes uint64, lastProgress *time.Time, start time.Time) {
	now := time.Now()
	if !lastProgress.IsZero() && now.Sub(*lastProgress) < time.Second {
		return
	}
	*lastProgress = now
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.001 {
		return
	}
	fmt.Fprintf(os.Stderr, "Progress: %s, speed %s/s\n", formatBytes(bytes), formatBytes(uint64(float64(bytes)/elapsed)))
}

func startCounting(hostSpawn bool, sendArgs []string) uint64 {
	command := btrfsSendCommand(hostSpawn, sendArgs)
	command.Stderr = os.Stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "create btrfs pipe:", err)
		os.Exit(1)
	}
	if err := command.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "start btrfs send:", err)
		os.Exit(1)
	}

	start := time.Now()
	changed, parseErr := countChangedBytesWithProgress(stdout, progressPrinter)
	if parseErr == nil {
		elapsed := time.Since(start).Seconds()
		if elapsed < 0.001 {
			elapsed = 0.001
		}
		fmt.Fprintf(os.Stderr, "Progress: %s, speed %s/s\n", formatBytes(changed), formatBytes(uint64(float64(changed)/elapsed)))
	}
	if parseErr != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		fmt.Fprintln(os.Stderr, "parse btrfs send:", parseErr)
		os.Exit(1)
	}
	waitErr := command.Wait()
	if waitErr != nil {
		fmt.Fprintln(os.Stderr, "btrfs send:", waitErr)
		os.Exit(1)
	}
	return changed
}
