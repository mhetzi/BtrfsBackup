package anzeiger

import (
	"context"
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/utils"
	"os/exec"
	"time"
)

type Plymouth struct {
	// Add fields if necessary
	ctx context.Context

	cancel   context.CancelFunc
	exec_ctx context.Context

	last_text string
	action    string
}

// NewPlymouth creates a new instance of Plymouth.
func NewPlymouth(ctx context.Context, btrfsCallbacks *[]btrfs.SendProgressCallback) *Plymouth {
	this := &Plymouth{
		ctx: ctx,
	}
	*btrfsCallbacks = append(*btrfsCallbacks, this.SendProgress)
	return this
}

func (this *Plymouth) HideText() error {
	if this.last_text == "" {
		return nil // Nothing to hide
	}
	if this.cancel != nil {
		this.cancel()
	}
	args := make([]string, 0, 10)
	args = append(args, "display-message")
	args = append(args, "--text")
	args = append(args, this.last_text)
	this.last_text = ""

	exec_ctx, cancel := context.WithCancel(this.ctx)
	this.cancel = cancel
	this.exec_ctx = exec_ctx

	stdio.OutPrintf("Hiding text in Plymouth...\n")
	cmd := exec.CommandContext(exec_ctx, "/usr/bin/plymouth", args...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to hide text: %w", err)
	}

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("failed to wait for command: %w", err)
	}

	return nil
}

func (this *Plymouth) ShowText(text string) error {
	if text == "" {
		return this.HideText()
	}

	if this.cancel != nil {
		this.cancel()
	}

	if this.last_text != "" {
		if err := this.HideText(); err != nil {
			return fmt.Errorf("failed to hide previous text: %w", err)
		}
	}

	stdio.OutPrintf("Showing text in Plymouth: %s\n", text)
	args := make([]string, 0, 10)
	args = append(args, "display-message")
	args = append(args, "--text")
	args = append(args, text)
	this.last_text = text

	exec_ctx, cancel := context.WithCancel(this.ctx)
	this.cancel = cancel
	this.exec_ctx = exec_ctx

	cmd := exec.CommandContext(exec_ctx, "/usr/bin/plymouth", args...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to show text: %w", err)
	}

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("failed to wait for command: %w", err)
	}

	return nil
}

func (this *Plymouth) SendProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	percent := 0
	if total > 0 {
		progress := float64(sent) * 100 / float64(total)
		if progress >= 100 {
			percent = 100
		} else if progress > 0 {
			percent = int(progress)
		}
	}
	rate, eta := TransferRateAndETA(sent, total, elapsed)
	txt_string := fmt.Sprintf("%s: Progress: %d%%, Transferred: %s, Total: %s, Elapsed: %s, Rate: %s, ETA: %s, Buffered: %s, Buffer size: %s",
		this.action,
		percent,
		utils.FormatBytes(sent),
		utils.FormatBytes(total),
		elapsed,
		rate,
		eta,
		utils.FormatBytes(uint64(buff_unread)),
		utils.FormatBytes(uint64(buff_size)),
	)
	this.ShowText(txt_string)
}

func (this *Plymouth) SetAction(action string) {
	this.action = action
	if this.last_text != "" {
		this.ShowText(fmt.Sprintf("%s: %s", this.action, this.last_text))
	}
}
