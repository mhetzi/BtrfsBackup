package anzeiger

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mhetzi/btrfsBackup/btrfs"
)

func TestUnixServerPublishesStateProgressLogsAndCompletion(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "progress.sock")
	var stdout io.Writer = io.Discard
	var stderr io.Writer = io.Discard
	var callbacks []btrfs.SendProgressCallback

	server, err := NewUnixServer(socketPath, &stdout, &stderr, &callbacks)
	if err != nil {
		t.Fatal(err)
	}
	mode, err := os.Stat(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := mode.Mode().Perm(); got != monitorSocketMode {
		t.Fatalf("socket mode = %#o, want %#o", got, monitorSocketMode)
	}

	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		server.Stop(1)
		t.Fatal(err)
	}
	defer conn.Close()
	decoder := json.NewDecoder(bufio.NewReader(conn))

	var state SrvMsg
	if err := decoder.Decode(&state); err != nil {
		server.Stop(1)
		t.Fatalf("decode initial state: %v", err)
	}
	if state.Type != "state" || len(state.LogEntries) != 0 {
		server.Stop(1)
		t.Fatalf("initial state = %#v", state)
	}

	server.unixSendProgress(2048, 4096, 2*time.Second, 12, 64)
	var progress SrvMsg
	if err := decoder.Decode(&progress); err != nil {
		server.Stop(1)
		t.Fatalf("decode progress: %v", err)
	}
	if progress.Type != "progress" || progress.SentBytes != 2048 || progress.TotalBytes != 4096 || progress.BuffUnread != 12 || progress.BuffSize != 64 {
		server.Stop(1)
		t.Fatalf("progress = %#v", progress)
	}

	server.LogMessage("backup started", false)
	var logMessage SrvMsg
	if err := decoder.Decode(&logMessage); err != nil {
		server.Stop(1)
		t.Fatalf("decode log: %v", err)
	}
	if logMessage.Type != "log" || len(logMessage.LogEntries) != 1 {
		server.Stop(1)
		t.Fatalf("log message = %#v", logMessage)
	}

	stopped := make(chan struct{})
	go func() {
		server.Stop(0)
		close(stopped)
	}()
	var done SrvMsg
	if err := decoder.Decode(&done); err != nil {
		t.Fatalf("decode completion: %v", err)
	}
	if done.Type != "done" || !done.Done || done.ExitCode != 0 {
		t.Fatalf("completion = %#v", done)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("server Stop did not return")
	}
}

func TestMonitorProgressHelpers(t *testing.T) {
	if got := progressPercent(1, 0); got != 0 {
		t.Errorf("progressPercent(1, 0) = %d, want 0", got)
	}
	if got := progressPercent(3, 2); got != 100 {
		t.Errorf("progressPercent(3, 2) = %d, want 100", got)
	}
	if got := formatTotal(0); got != "unknown" {
		t.Errorf("formatTotal(0) = %q, want unknown", got)
	}
	if got := monitorDoneText(7); got != "Backup failed (exit code 7); waiting for next run" {
		t.Errorf("monitorDoneText(7) = %q", got)
	}
}

func TestRemoveStaleMonitorSocket(t *testing.T) {
	stalePath := filepath.Join(t.TempDir(), "stale.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: stalePath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleMonitorSocket(stalePath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("stale socket still exists, stat error = %v", err)
	}

	regularPath := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(regularPath, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleMonitorSocket(regularPath); err == nil {
		t.Fatal("regular file was accepted as a stale socket")
	}
	if _, err := os.Stat(regularPath); err != nil {
		t.Fatalf("regular file was removed: %v", err)
	}

	activePath := filepath.Join(t.TempDir(), "active.sock")
	activeListener, err := net.ListenUnix("unix", &net.UnixAddr{Name: activePath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	activeListener.SetUnlinkOnClose(false)
	defer activeListener.Close()
	if err := removeStaleMonitorSocket(activePath); err == nil {
		t.Fatal("active socket was accepted as stale")
	}
	conn, err := net.Dial("unix", activePath)
	if err != nil {
		t.Fatalf("active socket was removed: %v", err)
	}
	_ = conn.Close()
}

func TestUnixServerBoundsLogHistory(t *testing.T) {
	server := &UnixServer{
		clients: make(map[*monitorClient]struct{}),
		msg_buff: SrvMsg{
			LogEntries: make([]string, 0, maxMonitorLogs),
		},
	}
	for i := 0; i < maxMonitorLogs+5; i++ {
		server.LogMessage(fmt.Sprintf("log %d", i), false)
	}
	if got := len(server.msg_buff.LogEntries); got != maxMonitorLogs {
		t.Fatalf("log history length = %d, want %d", got, maxMonitorLogs)
	}
	if got := server.msg_buff.LogEntries[0]; got != "[log 5](fg:green,bg:)" {
		t.Errorf("first retained log = %q, want oldest retained entry", got)
	}
}

func TestMonitorSocketReconnectsWhenServiceRestarts(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "progress.sock")
	var stdout io.Writer = io.Discard
	var stderr io.Writer = io.Discard
	var callbacks []btrfs.SendProgressCallback

	server, err := NewUnixServer(socketPath, &stdout, &stderr, &callbacks)
	if err != nil {
		t.Fatal(err)
	}
	updates := make(chan monitorUpdate, 32)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	monitorDone := make(chan struct{})
	go func() {
		monitorSocket(ctx, socketPath, updates)
		close(monitorDone)
	}()

	if update := nextMonitorUpdate(t, updates); !update.connected {
		t.Fatalf("first update = %#v, want connected", update)
	}
	if update := nextMonitorUpdate(t, updates); update.message.Type != "state" {
		t.Fatalf("second update = %#v, want initial state", update)
	}

	stopped := make(chan struct{})
	go func() {
		server.Stop(0)
		close(stopped)
	}()
	if update := nextMonitorUpdate(t, updates); update.message.Type != "done" || update.message.ExitCode != 0 {
		t.Fatalf("completion update = %#v", update)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("first server did not stop")
	}
	_ = nextMonitorUpdate(t, updates)

	server, err = NewUnixServer(socketPath, &stdout, &stderr, &callbacks)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Stop(0)

	deadline := time.After(4 * time.Second)
	connected := false
	gotState := false
	for !connected || !gotState {
		select {
		case update := <-updates:
			if update.connected {
				connected = true
			}
			if update.message.Type == "state" {
				gotState = true
			}
		case <-deadline:
			t.Fatalf("monitor did not reconnect (connected=%t, state=%t)", connected, gotState)
		}
	}

	cancel()
	select {
	case <-monitorDone:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor client did not stop after cancellation")
	}
}

func nextMonitorUpdate(t *testing.T, updates <-chan monitorUpdate) monitorUpdate {
	t.Helper()
	select {
	case update := <-updates:
		return update
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for monitor update")
		return monitorUpdate{}
	}
}
