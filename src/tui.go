package main

import (
	"bufio"
	"fmt"
	"io"
	"mhetzi/btrfsBackup/btrfs"
	"os"
	"strings"
	"sync"
	"time"

	ui "github.com/metaspartan/gotui/v5"
	"github.com/metaspartan/gotui/v5/widgets"
)

type TuiAppState struct {
	app_lock sync.Mutex
	app      *ui.Application

	sentBytes, totalBytes, elapsedTime, buffUnread, buffSize *widgets.Paragraph
	progressBar                                              *widgets.LineGauge
	snapshot_name                                            string

	rootFlex     *widgets.Flex
	progressGrid *ui.Grid
	logList      *widgets.List

	logs        []string
	followLog   bool
	stopChan    chan bool
	stoppedChan chan bool
}

func (state *TuiAppState) tuiSendProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	percent := float64(sent) * 100 / float64(total)

	state.app_lock.Lock()
	state.sentBytes.Text = fmt.Sprintf("Transferred: %s", btrfs.FormatBytes(sent))
	state.totalBytes.Text = fmt.Sprintf("Total: %s", btrfs.FormatBytes(total))
	state.elapsedTime.Text = fmt.Sprintf("Elapsed: %s", elapsed)
	state.buffUnread.Text = fmt.Sprintf("Buffered: %s", btrfs.FormatBytes(uint64(buff_unread)))
	state.buffSize.Text = fmt.Sprintf("Buffer size: %s", btrfs.FormatBytes(uint64(buff_size)))
	state.progressBar.Percent = int(percent)
	state.app_lock.Unlock()
	state.stopChan <- false
}

func CreateAppState() *TuiAppState {
	state := &TuiAppState{
		snapshot_name: "No snapshot",
		logs:          make([]string, 0, 1000),
		stopChan:      make(chan bool),
		stoppedChan:   make(chan bool),
		followLog:     true,
		app_lock:      sync.Mutex{},
	}

	old_stdout := stdout
	old_stderr := stderr

	fmt.Fprint(stdout, "Redirecting stdout/stderr to log list...\n")
	infoPipeRead, infoPipeWrite := io.Pipe()
	stdout = infoPipeWrite
	errPipeRead, errPipeWrite := io.Pipe()
	stderr = errPipeWrite

	fmt.Fprintln(old_stdout, "Starting Log Scanners...")
	go func() {
		infoScanner := bufio.NewScanner(infoPipeRead)
		for infoScanner.Scan() {
			state.LogMessage(infoScanner.Text(), false)
		}
		if infoScanner.Err() != nil {
			state.LogMessage(infoScanner.Err().Error(), false)
		}
	}()
	go func() {
		errScanner := bufio.NewScanner(errPipeRead)
		for errScanner.Scan() {
			state.LogMessage(errScanner.Text(), true)
		}
		if errScanner.Err() != nil {
			state.LogMessage(errScanner.Err().Error(), true)
		}
	}()

	fmt.Fprintln(old_stdout, "Building UI...")
	flex := widgets.NewFlex()
	flex.Direction = widgets.FlexColumn
	state.rootFlex = flex
	// state.app.SetRoot(flex, true)

	/* Progress section */
	state.progressGrid = ui.NewGrid()
	state.progressGrid.Border = true
	state.progressGrid.BorderStyle = ui.NewStyle(ui.ColorLightCyan)
	state.progressGrid.Title = "Progress"

	state.progressBar = widgets.NewLineGauge()
	state.progressBar.Percent = 0
	state.progressBar.LineColor = ui.ColorGreen
	state.progressBar.BarRune = '▰'
	state.progressBar.BarRuneEmpty = '▱'
	state.progressBar.LabelStyle = ui.NewStyle(ui.ColorCrimson)
	state.progressBar.TitleStyle = ui.NewStyle(ui.ColorLightCyan)
	state.progressBar.Title = state.snapshot_name
	state.progressBar.TitleRight = "100%"

	state.sentBytes = widgets.NewParagraph()
	state.sentBytes.Text = "Transferred: 0 B"
	state.sentBytes.TextAlignment = ui.AlignLeft
	state.sentBytes.Border = false

	state.totalBytes = widgets.NewParagraph()
	state.totalBytes.Text = "Total: 0 B"
	state.totalBytes.TextAlignment = ui.AlignCenter
	state.totalBytes.Border = false

	state.elapsedTime = widgets.NewParagraph()
	state.elapsedTime.Text = "Elapsed: 0 s"
	state.elapsedTime.TextAlignment = ui.AlignRight
	state.elapsedTime.Border = false

	state.buffUnread = widgets.NewParagraph()
	state.buffUnread.Text = "Buffered: 0 B"
	state.buffUnread.TextAlignment = ui.AlignLeft
	state.buffUnread.Border = false

	state.buffSize = widgets.NewParagraph()
	state.buffSize.Text = "Buffer Size: 0 B"
	state.buffSize.TextAlignment = ui.AlignRight
	state.buffSize.Border = false

	state.progressGrid.Set(
		ui.NewRow(1.0/4,
			ui.NewCol(1.0/3, state.sentBytes),
			ui.NewCol(1.0/3, state.totalBytes),
			ui.NewCol(1.0/3, state.elapsedTime),
		),
		ui.NewRow(2.0/4,
			ui.NewCol(1.0, state.progressBar),
		),
		ui.NewRow(1.0/4,
			ui.NewCol(1.0/2, state.buffUnread),
			ui.NewCol(1.0/2, state.buffSize),
		),
	)

	fmt.Fprintln(old_stdout, "UI built.\n Registering progress callbacks...")
	Btrfs_send_progress_callbacks = append(Btrfs_send_progress_callbacks, state.tuiSendProgress)

	state.logList = widgets.NewList()
	state.logList.SelectedStyle = ui.NewStyle(ui.ColorGold, ui.ColorMistyRose)
	state.rootFlex.AddItem(state.progressGrid, 15, 0, false)
	state.rootFlex.AddItem(state.logList, 0, 1, false)

	if err := ui.Init(); err != nil {
		fmt.Fprintf(old_stderr, "ui.init %v", err)
		return nil
	}

	w, h := ui.TerminalDimensions()
	state.rootFlex.SetRect(0, 0, w, h)

	if b, ok := old_stdout.(*bufio.Writer); ok {
		b.Flush()
	}
	if b, ok := old_stderr.(*bufio.Writer); ok {
		b.Flush()
	}

	return state
}

func (state *TuiAppState) Stop() {
	stdout = bufio.NewWriter(os.Stdout)
	stderr = bufio.NewWriter(os.Stderr)
	state.stopChan <- true
}

func (state *TuiAppState) LogMessage(msg string, err bool) {
	msg = strings.ReplaceAll(msg, "[", "⌜")
	msg = strings.ReplaceAll(msg, "]", "⌟")
	msg = strings.ReplaceAll(msg, "(", "❪")
	msg = strings.ReplaceAll(msg, ")", "❫")

	var color = "green"
	if err {
		color = "crimson"
	}
	fs := fmt.Sprintf("[%.200s](fg:%s,bg:)", msg, color)

	state.app_lock.Lock()
	state.logs = append(state.logs, fs)
	state.logList.Rows = state.logs
	if state.followLog {
		state.logList.ScrollBottom()
	}
	ui.Render(state.rootFlex)
	state.app_lock.Unlock()
}

func (state *TuiAppState) Loop() {
	fmt.Fprintln(stdout, "Entering TUI loop...")
	// Update Function
	tickerCount := 0
	uiEvents := ui.PollEvents()
	ticker := time.NewTicker(150 * time.Millisecond) // 10 FPS updates
	defer func() {
		fmt.Fprintln(stdout, "Exiting TUI loop...")
		ticker.Stop()
		ui.Close()
		state.stoppedChan <- true
	}()

	ui.Render(state.rootFlex)

	for {
		select {
		case e := <-uiEvents:
			switch e.ID {
			case "q", "<C-c>":
				return
			case "<Up>":
				fallthrough
			case "<MouseWheelUp>":
				state.app_lock.Lock()
				state.logList.ScrollUp()
				state.followLog = false
				ui.Render(state.rootFlex)
				state.app_lock.Unlock()
			case "<Down>":
				fallthrough
			case "<MouseWheelDown>":
				state.app_lock.Lock()
				state.logList.ScrollDown()
				l := len(state.logList.Rows)
				state.followLog = state.logList.SelectedRow != l
				state.app_lock.Unlock()
				ui.Render(state.rootFlex)
			case "<Resize>":
				state.app_lock.Lock()
				payload := e.Payload.(ui.Resize)
				state.rootFlex.SetRect(0, 0, payload.Width, payload.Height)

				ui.Render(state.rootFlex)
				state.app_lock.Unlock()
			}
		case <-ticker.C:
			state.app_lock.Lock()
			state.progressBar.Title = state.snapshot_name
			state.app_lock.Unlock()
			tickerCount++
			ui.Clear()
			ui.Render(state.rootFlex)
		case stop := <-state.stopChan:
			if stop {
				return
			}
			state.app_lock.Lock()
			ui.Render(state.rootFlex)
			state.app_lock.Unlock()
		}
	}
}

func (state *TuiAppState) TuiSetSnapshotName(name string) {
	state.app_lock.Lock()
	defer state.app_lock.Unlock()
	state.snapshot_name = name
	state.progressBar.Title = name
	ui.Render(state.rootFlex)
}

func (state *TuiAppState) tuiCountProgressPrinter(bytes uint64, lastProgress *time.Time, start time.Time) {
	now := time.Now()
	if !lastProgress.IsZero() && now.Sub(*lastProgress) < time.Second {
		return
	}
	*lastProgress = now
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.001 {
		return
	}
	state.app_lock.Lock()
	defer state.app_lock.Unlock()
	state.sentBytes.Text = fmt.Sprintf("Counted: %s", btrfs.FormatBytes(bytes))
	state.elapsedTime.Text = fmt.Sprintf("Elapsed: %s", time.Since(start))
	state.progressBar.Percent = int(bytes % 100)
	ui.Render(state.rootFlex)
}

func DoTuiTest() {
	tui := CreateAppState()
	go tui.Loop()

	ticker := time.NewTicker(250 * time.Millisecond) // 1 FPS updates
	defer ticker.Stop()

	var count uint8 = 0
	started := time.Now()

	for {
		select {
		case <-ticker.C:
			tui.tuiSendProgress(uint64(count), 255, time.Since(started), 0, 0)
			count++
			if count%10 == 0 {
				tui.LogMessage(fmt.Sprintf("tuiSendProgress: %d/%d", count, 255), false)
			}
			if count%50 == 0 {
				tui.LogMessage(fmt.Sprintf("tuiSendProgress: %d/%d", count, 255), true)
			}
			if count == 2 {
				tui.LogMessage("garbled snapshot /mnt/archiv/marcel-laptop/home.2026-08-30T21:48:13+020000", false)
			}
		case <-tui.stoppedChan:
			return
		}
	}
}
