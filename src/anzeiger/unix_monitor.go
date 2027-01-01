package anzeiger

import (
	"context"
	"encoding/json"
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/utils"
	"net"
	"os"
	"time"

	ui "github.com/metaspartan/gotui/v5"
	"github.com/metaspartan/gotui/v5/widgets"
	"golang.org/x/term"
)

type monitorUpdate struct {
	message       SrvMsg
	connected     bool
	connectionErr error
}

func RunMonitor(socketPath string) error {
	if socketPath == "" {
		return fmt.Errorf("progress_report_sock is not configured")
	}

	if err := ui.Init(); err != nil {
		return fmt.Errorf("initialize monitor UI: %w", err)
	}
	defer ui.Close()

	status := widgets.NewParagraph()
	status.Text = "Waiting for backup service..."
	status.Border = true
	status.Title = "Connection"

	progressText := widgets.NewParagraph()
	progressText.Text = "Transferred: 0 B | Total: unknown | Elapsed: 0s"
	progressText.Border = true
	progressText.Title = "Progress"

	rateText := widgets.NewParagraph()
	rateText.Text = "Rate: -- | ETA: -- | Buffered: 0 B / 0 B"
	rateText.Border = true
	rateText.Title = "Transfer Stats"

	progressBar := widgets.NewLineGauge()
	progressBar.Percent = 0
	progressBar.LineColor = ui.ColorGreen
	progressBar.BarRune = '▰'
	progressBar.BarRuneEmpty = '▱'

	logList := widgets.NewList()
	logList.SelectedStyle = ui.NewStyle(ui.ColorGold, ui.ColorMistyRose)

	flex := widgets.NewFlex()
	flex.Direction = widgets.FlexColumn
	flex.AddItem(status, 3, 0, false)
	flex.AddItem(progressText, 3, 0, false)
	flex.AddItem(progressBar, 3, 0, false)
	flex.AddItem(rateText, 3, 0, false)
	flex.AddItem(logList, 0, 1, false)
	width, height := ui.TerminalDimensions()
	flex.SetRect(0, 0, width, height)

	updates := make(chan monitorUpdate, 32)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go monitorSocket(ctx, socketPath, updates)

	uiEvents := ui.PollEvents()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	followLog := true
	var current SrvMsg

	var termOscProgress *TerminalProgressBar
	if term.IsTerminal(int(os.Stdout.Fd())) {
		termOscProgress = NewTerminalProgressBar(nil)
		stdio.OutPrintf("Terminal Progress Bar enabled\n")
		defer termOscProgress.Finish()
	}

	ui.Render(flex)
	for {
		select {
		case update := <-updates:
			if update.connectionErr != nil {
				if !current.Done {
					status.Text = "Waiting for backup service... " + update.connectionErr.Error()
					if termOscProgress != nil {
						termOscProgress.SetAction("Waiting...")
					}
				}
				ui.Render(flex)
				continue
			}
			if update.connected {
				status.Text = "Connected; receiving backup status"
				if termOscProgress != nil {
					termOscProgress.SetAction("Connected...")
				}
				continue
			}
			msg := update.message
			switch msg.Type {
			case "state":
				current = msg
				logList.Rows = append([]string(nil), msg.LogEntries...)
				progressText.Text = fmt.Sprintf(
					"Transferred: %s | Total: %s | Elapsed: %s",
					utils.FormatBytes(msg.SentBytes),
					formatTotal(msg.TotalBytes),
					msg.ElapsedTime.Round(time.Second),
				)
				rate, eta := TransferRateAndETA(msg.SentBytes, msg.TotalBytes, msg.ElapsedTime)
				rateText.Text = fmt.Sprintf("Rate: %s | ETA: %s | Buffered: %s / %s", rate, eta, utils.FormatBytes(msg.BuffUnread), utils.FormatBytes(msg.BuffSize))
				progressBar.Title = msg.SnapshotMessage
				progressBar.Percent = progressPercent(msg.SentBytes, msg.TotalBytes)
				if msg.Done {
					status.Text = monitorDoneText(msg.ExitCode)
				} else {
					status.Text = "Backup running"
				}
				if termOscProgress != nil {
					if msg.Done {
						termOscProgress.Finish()
						termOscProgress.SetAction("")
					} else {
						termOscProgress.SetAction(msg.SnapshotMessage)
						termOscProgress.SendProgress(msg.SentBytes, msg.TotalBytes, msg.ElapsedTime, int(msg.BuffUnread), int(msg.BuffSize))
					}
				}
				if followLog {
					logList.ScrollBottom()
				}
			case "log":
				current.LogEntries = append(current.LogEntries, msg.LogEntries...)
				if len(current.LogEntries) > maxMonitorLogs {
					current.LogEntries = current.LogEntries[len(current.LogEntries)-maxMonitorLogs:]
				}
				logList.Rows = append([]string(nil), current.LogEntries...)
				if followLog {
					logList.ScrollBottom()
				}
			case "snapshot":
				current.SnapshotMessage = msg.SnapshotMessage
				progressBar.Title = msg.SnapshotMessage
				if termOscProgress != nil {
					termOscProgress.SetAction(msg.SnapshotMessage)
				}
			case "progress":
				current.SentBytes = msg.SentBytes
				current.TotalBytes = msg.TotalBytes
				current.ElapsedTime = msg.ElapsedTime
				current.BuffUnread = msg.BuffUnread
				current.BuffSize = msg.BuffSize
				progressText.Text = fmt.Sprintf(
					"Transferred: %s | Total: %s | Elapsed: %s",
					utils.FormatBytes(msg.SentBytes),
					formatTotal(msg.TotalBytes),
					msg.ElapsedTime.Round(time.Second),
				)
				rate, eta := TransferRateAndETA(msg.SentBytes, msg.TotalBytes, msg.ElapsedTime)
				rateText.Text = fmt.Sprintf("Rate: %s | ETA: %s | Buffered: %s / %s", rate, eta, utils.FormatBytes(msg.BuffUnread), utils.FormatBytes(msg.BuffSize))
				progressBar.Percent = progressPercent(msg.SentBytes, msg.TotalBytes)
				if termOscProgress != nil {
					termOscProgress.SendProgress(msg.SentBytes, msg.TotalBytes, msg.ElapsedTime, int(msg.BuffUnread), int(msg.BuffSize))
				}
			case "done":
				current.Done = true
				current.ExitCode = msg.ExitCode
				status.Text = monitorDoneText(msg.ExitCode)
				progressBar.Title = msg.SnapshotMessage
				if termOscProgress != nil {
					termOscProgress.Finish()
					termOscProgress.SetAction("")
				}
			}
			ui.Render(flex)
		case event := <-uiEvents:
			if isQuitKey(event.ID) {
				return nil
			}
			switch event.ID {
			case "<Up>", "<MouseWheelUp>":
				logList.ScrollUp()
				followLog = false
				ui.Render(flex)
			case "<Down>", "<MouseWheelDown>":
				logList.ScrollDown()
				followLog = logList.SelectedRow >= len(logList.Rows)-1
				ui.Render(flex)
			case "<Resize>":
				if resize, ok := event.Payload.(ui.Resize); ok {
					flex.SetRect(0, 0, resize.Width, resize.Height)
					ui.Render(flex)
				}
			}
		case <-ticker.C:
			ui.Render(flex)
		}
	}
}

func monitorSocket(ctx context.Context, socketPath string, updates chan<- monitorUpdate) {
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := net.DialTimeout("unix", socketPath, time.Second)
		if err != nil {
			if !sendMonitorUpdate(ctx, updates, monitorUpdate{connectionErr: err}) {
				return
			}
			if !waitForMonitorRetry(ctx) {
				return
			}
			continue
		}

		stopClose := context.AfterFunc(ctx, func() {
			_ = conn.Close()
		})
		if !sendMonitorUpdate(ctx, updates, monitorUpdate{connected: true}) {
			stopClose()
			_ = conn.Close()
			return
		}
		decoder := json.NewDecoder(conn)
		doneReceived := false
		for {
			var message SrvMsg
			if err := decoder.Decode(&message); err != nil {
				stopClose()
				_ = conn.Close()
				if ctx.Err() != nil {
					return
				}
				if !doneReceived && !sendMonitorUpdate(ctx, updates, monitorUpdate{connectionErr: err}) {
					return
				}
				break
			}
			if message.Done || message.Type == "done" {
				doneReceived = true
			}
			if !sendMonitorUpdate(ctx, updates, monitorUpdate{message: message}) {
				stopClose()
				_ = conn.Close()
				return
			}
		}
		if !waitForMonitorRetry(ctx) {
			return
		}
	}
}

func sendMonitorUpdate(ctx context.Context, updates chan<- monitorUpdate, update monitorUpdate) bool {
	select {
	case updates <- update:
		return true
	case <-ctx.Done():
		return false
	}
}

func waitForMonitorRetry(ctx context.Context) bool {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func formatTotal(total uint64) string {
	if total == 0 {
		return "unknown"
	}
	return utils.FormatBytes(total)
}

func progressPercent(sent, total uint64) int {
	if total == 0 || sent == 0 {
		return 0
	}
	if sent >= total {
		return 100
	}
	return int(float64(sent) * 100 / float64(total))
}

func monitorDoneText(exitCode int) string {
	if exitCode == 0 {
		return "Backup completed; waiting for next run"
	}
	return fmt.Sprintf("Backup failed (exit code %d); waiting for next run", exitCode)
}
