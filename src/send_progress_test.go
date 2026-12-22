package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"mhetzi/btrfsBackup/anzeiger"
)

func TestPrintSendProgressReplacesCurrentLine(t *testing.T) {
	oldStderr := stderr
	oldTUI, oldUnix := tuiAppState, unixState
	oldLineOpen := sendProgressLineOpen
	defer func() {
		stderr = oldStderr
		tuiAppState, unixState = oldTUI, oldUnix
		sendProgressLineOpen = oldLineOpen
	}()

	var output bytes.Buffer
	stderr = &output
	tuiAppState, unixState = nil, nil
	sendProgressLineOpen = false

	printSendProgress(50, 100, time.Second, 0, 100)
	printSendProgress(75, 100, 2*time.Second, 0, 100)
	if got := output.String(); strings.Count(got, "\r\x1b[K") != 2 || strings.Contains(got, "\n") {
		t.Fatalf("progress output = %q, want two in-place updates without a newline", got)
	}

	finishSendProgress()
	if got := output.String(); !strings.HasSuffix(got, "\n") {
		t.Fatalf("finished progress output = %q, want a trailing newline", got)
	}
	if sendProgressLineOpen {
		t.Fatal("progress line remains marked open after finishing")
	}
}

func TestPrintSendProgressDoesNotWriteOverTUI(t *testing.T) {
	oldStderr := stderr
	oldTUI, oldUnix := tuiAppState, unixState
	oldLineOpen := sendProgressLineOpen
	defer func() {
		stderr = oldStderr
		tuiAppState, unixState = oldTUI, oldUnix
		sendProgressLineOpen = oldLineOpen
	}()

	var output bytes.Buffer
	stderr = &output
	tuiAppState = &anzeiger.TuiAppState{}
	unixState = nil
	sendProgressLineOpen = false

	printSendProgress(50, 100, time.Second, 0, 100)
	if output.Len() != 0 {
		t.Fatalf("progress output while TUI is active = %q, want empty", output.String())
	}
}
