package anzeiger

import (
	"bufio"
	"fmt"
	"io"
	"mhetzi/btrfsBackup/btrfs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ui "github.com/metaspartan/gotui/v5"
	"github.com/metaspartan/gotui/v5/widgets"
)

type TuiAppState struct {
	app_lock sync.Mutex
	app      *ui.Application

	sentBytes, totalBytes, elapsedTime, transferRate, eta, buffUnread, buffSize *widgets.Paragraph
	progressBar                                                                 *widgets.LineGauge
	snapshot_name                                                               string

	rootFlex     *widgets.Flex
	progressGrid *ui.Grid
	logList      *widgets.List

	logs          []string
	followLog     bool
	stopChan      chan bool
	stopRequested chan struct{}
	stopOnce      sync.Once
	stopped       atomic.Bool
	stdoutPipe    *io.PipeWriter
	stderrPipe    *io.PipeWriter
	/* True when the TUI is stopped */
	StoppedChan chan bool
	/* stdout and stderr are redirected to the log list */
	stdout, stderr *io.Writer
}

func (state *TuiAppState) TuiSendProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	percent := 0
	if total > 0 {
		progress := float64(sent) * 100 / float64(total)
		if progress >= 100 {
			percent = 100
		} else if progress > 0 {
			percent = int(progress)
		}
	}
	rate, eta := transferRateAndETA(sent, total, elapsed)

	state.app_lock.Lock()
	if state.stopped.Load() {
		state.app_lock.Unlock()
		return
	}
	state.sentBytes.Text = fmt.Sprintf("Transferred: %s", btrfs.FormatBytes(sent))
	state.totalBytes.Text = fmt.Sprintf("Total: %s", btrfs.FormatBytes(total))
	state.elapsedTime.Text = fmt.Sprintf("Elapsed: %s", elapsed)
	state.transferRate.Text = fmt.Sprintf("Rate: %s", rate)
	state.eta.Text = fmt.Sprintf("ETA: %s", eta)
	state.buffUnread.Text = fmt.Sprintf("Buffered: %s", btrfs.FormatBytes(uint64(buff_unread)))
	state.buffSize.Text = fmt.Sprintf("Buffer size: %s", btrfs.FormatBytes(uint64(buff_size)))
	state.progressBar.Percent = percent
	state.app_lock.Unlock()
	select {
	case state.stopChan <- false:
	default:
	}
}

func CreateAppState(stdout, stderr *io.Writer, btrfs_callbacks *[]btrfs.SendProgressCallback) *TuiAppState {
	state := &TuiAppState{
		snapshot_name: "No snapshot",
		logs:          make([]string, 0, 1000),
		stopChan:      make(chan bool, 1),
		stopRequested: make(chan struct{}),
		StoppedChan:   make(chan bool),
		followLog:     true,
		app_lock:      sync.Mutex{},
	}

	old_stdout := *stdout
	old_stderr := *stderr

	fmt.Fprint(*stdout, "Redirecting stdout/stderr to log list...\n")
	infoPipeRead, infoPipeWrite := io.Pipe()
	*stdout = infoPipeWrite
	state.stdoutPipe = infoPipeWrite
	errPipeRead, errPipeWrite := io.Pipe()
	*stderr = errPipeWrite
	state.stderrPipe = errPipeWrite
	state.stdout = stdout
	state.stderr = stderr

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

	state.transferRate = widgets.NewParagraph()
	state.transferRate.Text = "Rate: --"
	state.transferRate.TextAlignment = ui.AlignLeft
	state.transferRate.Border = false

	state.eta = widgets.NewParagraph()
	state.eta.Text = "ETA: --"
	state.eta.TextAlignment = ui.AlignRight
	state.eta.Border = false

	state.buffUnread = widgets.NewParagraph()
	state.buffUnread.Text = "Buffered: 0 B"
	state.buffUnread.TextAlignment = ui.AlignLeft
	state.buffUnread.Border = false

	state.buffSize = widgets.NewParagraph()
	state.buffSize.Text = "Buffer Size: 0 B"
	state.buffSize.TextAlignment = ui.AlignRight
	state.buffSize.Border = false

	state.progressGrid.Set(
		ui.NewRow(1.0/5,
			ui.NewCol(1.0/3, state.sentBytes),
			ui.NewCol(1.0/3, state.totalBytes),
			ui.NewCol(1.0/3, state.elapsedTime),
		),
		ui.NewRow(2.0/5,
			ui.NewCol(1.0, state.progressBar),
		),
		ui.NewRow(1.0/5,
			ui.NewCol(1.0/2, state.transferRate),
			ui.NewCol(1.0/2, state.eta),
		),
		ui.NewRow(1.0/5,
			ui.NewCol(1.0/2, state.buffUnread),
			ui.NewCol(1.0/2, state.buffSize),
		),
	)

	fmt.Fprintln(old_stdout, "UI built.\n Registering progress callbacks...")
	*btrfs_callbacks = append(*btrfs_callbacks, state.TuiSendProgress)

	state.logList = widgets.NewList()
	state.logList.SelectedStyle = ui.NewStyle(ui.ColorGold, ui.ColorMistyRose)
	state.rootFlex.AddItem(state.progressGrid, 15, 0, false)
	state.rootFlex.AddItem(state.logList, 0, 1, false)

	if err := ui.Init(); err != nil {
		fmt.Fprintf(old_stderr, "ui.init %v", err)
		state.Stop()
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

func transferRateAndETA(sent, total uint64, elapsed time.Duration) (string, string) {
	if elapsed <= 0 {
		return "--", "--"
	}

	bytesPerSecond := float64(sent) / elapsed.Seconds()
	rate := fmt.Sprintf("%s/s", btrfs.FormatBytes(uint64(bytesPerSecond)))
	if total == 0 || sent >= total || bytesPerSecond <= 0 {
		return rate, "--"
	}

	remainingSeconds := float64(total-sent) / bytesPerSecond
	maxDurationSeconds := float64(time.Duration(1<<63-1)) / float64(time.Second)
	if remainingSeconds > maxDurationSeconds {
		return rate, "--"
	}

	eta := time.Duration(remainingSeconds * float64(time.Second)).Round(time.Second)
	return rate, eta.String()
}

func (state *TuiAppState) Stop() {
	state.stopOnce.Do(func() {
		state.app_lock.Lock()
		state.stopped.Store(true)
		state.app_lock.Unlock()
		*state.stdout = os.Stdout
		*state.stderr = os.Stderr
		if err := state.stdoutPipe.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "close TUI stdout pipe: %v\n", err)
		}
		if err := state.stderrPipe.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "close TUI stderr pipe: %v\n", err)
		}
		close(state.stopRequested)
	})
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
	if state.stopped.Load() {
		state.app_lock.Unlock()
		return
	}
	state.logs = append(state.logs, fs)
	state.logList.Rows = state.logs
	if state.followLog {
		state.logList.ScrollBottom()
	}
	ui.Render(state.rootFlex)
	state.app_lock.Unlock()
}

func (state *TuiAppState) Loop() {
	fmt.Fprintln(*state.stdout, "Entering TUI loop...")
	// Update Function
	tickerCount := 0
	uiEvents := ui.PollEvents()
	ticker := time.NewTicker(150 * time.Millisecond) // 10 FPS updates
	defer func() {
		fmt.Fprintln(*state.stdout, "Exiting TUI loop...")
		ticker.Stop()
		state.app_lock.Lock()
		state.stopped.Store(true)
		state.app_lock.Unlock()
		ui.Close()
		state.StoppedChan <- true
	}()

	ui.Render(state.rootFlex)

	for {
		select {
		case e := <-uiEvents:
			if isQuitKey(e.ID) {
				return
			}
			switch e.ID {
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
		case <-state.stopRequested:
			return
		case <-state.stopChan:
			state.app_lock.Lock()
			ui.Render(state.rootFlex)
			state.app_lock.Unlock()
		}
	}
}

func isQuitKey(key string) bool {
	return strings.EqualFold(key, "q") || key == "<C-c>"
}

func (state *TuiAppState) TuiSetSnapshotName(name string) {
	state.app_lock.Lock()
	defer state.app_lock.Unlock()
	if state.stopped.Load() {
		return
	}
	name = fmt.Sprintf("| %s |", name)
	state.snapshot_name = name
	state.progressBar.Title = name
	ui.Render(state.rootFlex)
}

func (state *TuiAppState) TuiCountProgressPrinter(bytes uint64, lastProgress *time.Time, start time.Time) {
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
	if state.stopped.Load() {
		return
	}
	state.sentBytes.Text = fmt.Sprintf("Counted: %s", btrfs.FormatBytes(bytes))
	state.elapsedTime.Text = fmt.Sprintf("Elapsed: %s", time.Since(start))
	state.progressBar.Percent = int(bytes % 100)
	ui.Render(state.rootFlex)
}

func (state *TuiAppState) IsStopped() bool {
	return state.stopped.Load()
}

func DoTuiTest() {
	var stdout io.Writer = bufio.NewWriterSize(os.Stdout, 512)
	var stderr io.Writer = bufio.NewWriterSize(os.Stderr, 128)
	scall := make([]btrfs.SendProgressCallback, 0, 2)
	tui := CreateAppState(&stdout, &stderr, &scall)
	go tui.Loop()

	ticker := time.NewTicker(250 * time.Millisecond) // 1 FPS updates
	defer ticker.Stop()

	var count uint8 = 0
	started := time.Now()

	for {
		select {
		case <-ticker.C:
			tui.TuiSendProgress(uint64(count), 255, time.Since(started), 0, 0)
			count++
			if count%10 == 0 {
				tui.LogMessage(fmt.Sprintf("tuiSendProgress: %d/%d", count, 255), false)
			}
			if count%50 == 0 {
				tui.LogMessage(fmt.Sprintf("tuiSendProgress: %d/%d", count, 255), true)
			}
			if count == 2 {
				tui.LogMessage("garbled snapshot /mnt/archiv/marcel-laptop/home.2026-08-30T21:48:13+020000", false)
				tui.TuiSetSnapshotName("Test Snapname")
			}
		case <-tui.StoppedChan:
			return
		}
	}
}
