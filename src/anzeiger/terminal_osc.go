package anzeiger

/*
Show Progress in the terminal using a progress bar.
Simple wrapper around  OSC 9;4 Escape-Sequenz (\e]9;4;<status>;<prozent>\a
bash example: printf "\e]9;4;%d;%d\a" "$state" "$percent"

Change window title:
	printf "\e]0;Backup läuft...\a"
*/

import (
	"fmt"
	"mhetzi/btrfsBackup/btrfs"
	"os"
	"time"
)

type OSC9_4State uint8

const (
	OSC9_4StateFinished OSC9_4State = 0
	OSC9_4StateRunning  OSC9_4State = 1
	OSC9_4StateError    OSC9_4State = 2
	OSC9_4StateUnknown  OSC9_4State = 3
	OSC9_4StateWarning  OSC9_4State = 4
)

type TerminalProgressBar struct {
}

func NewTerminalProgressBar(btrfsCallbacks *[]btrfs.SendProgressCallback) *TerminalProgressBar {
	ret := &TerminalProgressBar{}
	if btrfsCallbacks != nil {
		*btrfsCallbacks = append(*btrfsCallbacks, ret.SendProgress)
	}
	return ret
}

func PrintOSC9_4(state_code OSC9_4State, progress uint8) {
	// state_code: 0 = finished, 1 = running, 2 = error, 3 = unknown, 4 = warning/paused
	// progress: 0-100
	fmt.Fprintf(os.Stdout, "\033]9;4;%d;%d\a", state_code, progress)
}

func (this *TerminalProgressBar) SendProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	state_code := OSC9_4StateRunning
	if (sent == 0 && total == 0) || (sent >= total && total > 0) {
		state_code = OSC9_4StateFinished
	}
	if sent > 0 && total == 0 {
		state_code = OSC9_4StateUnknown
	}
	var progress uint8 = 0
	if total > 0 {
		progress = uint8(float64(sent) * 100 / float64(total))
		if progress > 100 {
			progress = 100
		}
	}
	PrintOSC9_4(state_code, progress)
}

func (this *TerminalProgressBar) Finish() {
	PrintOSC9_4(OSC9_4StateFinished, 100)
}

func (this *TerminalProgressBar) SetAction(action string) {
	fmt.Fprintf(os.Stdout, "\033]0;%s\a", action)
}
