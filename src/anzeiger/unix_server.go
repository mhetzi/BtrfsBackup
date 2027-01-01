package anzeiger

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/btrfs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxMonitorLogs      = 1000
	monitorClientQueue  = 128
	monitorWriteTimeout = 2 * time.Second
	monitorSocketMode   = 0660
)

type SrvMsg struct {
	Type            string        `json:"type"`
	SnapshotMessage string        `json:"snapshot_message,omitempty"`
	SentBytes       uint64        `json:"sent_bytes,omitempty"`
	TotalBytes      uint64        `json:"total_bytes,omitempty"`
	BuffUnread      uint64        `json:"buff_unread,omitempty"`
	BuffSize        uint64        `json:"buff_size,omitempty"`
	ElapsedTime     time.Duration `json:"elapsed_time,omitempty"`
	LogEntries      []string      `json:"log_entries,omitempty"`
	Done            bool          `json:"done,omitempty"`
	ExitCode        int           `json:"exit_code,omitempty"`
}

type monitorClient struct {
	conn   *net.UnixConn
	out    chan []byte
	closed bool
}

type UnixServer struct {
	unix_path   string
	unix_listen *net.UnixListener
	lock        sync.Mutex
	clients     map[*monitorClient]struct{}
	msg_buff    SrvMsg

	stopping bool
	stopOnce sync.Once
	writers  sync.WaitGroup
	scanners sync.WaitGroup

	stdoutPipe, stderrPipe         *io.PipeWriter
	originalStdout, originalStderr io.Writer
}

func (srv *UnixServer) doListen() {
	for {
		sock, err := srv.unix_listen.AcceptUnix()
		if err != nil {
			srv.lock.Lock()
			stopping := srv.stopping
			srv.lock.Unlock()
			if !stopping {
				fmt.Fprintf(srv.originalStderr, "accept monitor client: %v\n", err)
			}
			return
		}

		srv.lock.Lock()
		if srv.stopping {
			srv.lock.Unlock()
			_ = sock.Close()
			return
		}
		client := &monitorClient{
			conn: sock,
			out:  make(chan []byte, monitorClientQueue),
		}
		data, err := encodeMonitorMessage(srv.stateMessageLocked())
		if err != nil {
			srv.lock.Unlock()
			_ = sock.Close()
			fmt.Fprintf(srv.originalStderr, "encode initial monitor state: %v\n", err)
			continue
		}
		srv.clients[client] = struct{}{}
		srv.enqueueLocked(client, data)
		srv.writers.Add(1)
		go srv.writeClient(client)
		srv.lock.Unlock()
	}
}

func (srv *UnixServer) writeClient(client *monitorClient) {
	defer srv.writers.Done()
	defer srv.removeClient(client)
	for message := range client.out {
		if err := client.conn.SetWriteDeadline(time.Now().Add(monitorWriteTimeout)); err != nil {
			return
		}
		if err := writeMonitorMessage(client.conn, message); err != nil {
			return
		}
	}
}

func writeMonitorMessage(output io.Writer, message []byte) error {
	for len(message) > 0 {
		n, err := output.Write(message)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(message) {
			return io.ErrShortWrite
		}
		message = message[n:]
	}
	return nil
}

func (srv *UnixServer) removeClient(client *monitorClient) {
	srv.lock.Lock()
	defer srv.lock.Unlock()
	srv.removeClientLocked(client)
}

func (srv *UnixServer) removeClientLocked(client *monitorClient) {
	if _, exists := srv.clients[client]; !exists {
		return
	}
	delete(srv.clients, client)
	if !client.closed {
		close(client.out)
		client.closed = true
	}
	_ = client.conn.Close()
}

func (srv *UnixServer) Stop(exitCode int) {
	srv.stopOnce.Do(func() {
		stdio.RedirectStdoutStderr(srv.originalStdout, srv.originalStderr)

		srv.lock.Lock()
		srv.stopping = true
		_ = srv.unix_listen.Close()
		srv.lock.Unlock()

		if err := srv.stdoutPipe.Close(); err != nil {
			fmt.Fprintf(srv.originalStderr, "close monitor stdout pipe: %v\n", err)
		}
		if err := srv.stderrPipe.Close(); err != nil {
			fmt.Fprintf(srv.originalStderr, "close monitor stderr pipe: %v\n", err)
		}
		srv.scanners.Wait()

		srv.lock.Lock()
		srv.msg_buff.Type = "done"
		srv.msg_buff.Done = true
		srv.msg_buff.ExitCode = exitCode
		if exitCode == 0 {
			srv.msg_buff.SnapshotMessage = "Backup completed"
		} else {
			srv.msg_buff.SnapshotMessage = fmt.Sprintf("Backup failed (exit code %d)", exitCode)
		}
		srv.publishLocked(srv.msg_buff)
		for client := range srv.clients {
			if !client.closed {
				close(client.out)
				client.closed = true
			}
		}
		srv.lock.Unlock()
		srv.writers.Wait()
	})
}

func (srv *UnixServer) stateMessageLocked() SrvMsg {
	state := srv.msg_buff
	state.Type = "state"
	state.LogEntries = append([]string(nil), srv.msg_buff.LogEntries...)
	return state
}

func (srv *UnixServer) publishLocked(msg SrvMsg) {
	data, err := encodeMonitorMessage(msg)
	if err != nil {
		fmt.Fprintf(srv.originalStderr, "encode monitor message: %v\n", err)
		return
	}
	for client := range srv.clients {
		srv.enqueueLocked(client, data)
	}
}

func encodeMonitorMessage(msg SrvMsg) ([]byte, error) {
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func (srv *UnixServer) enqueueLocked(client *monitorClient, data []byte) {
	message := append([]byte(nil), data...)
	select {
	case client.out <- message:
	default:
		srv.removeClientLocked(client)
	}
}

func (srv *UnixServer) LogMessage(msg string, isError bool) {
	msg = strings.ReplaceAll(msg, "[", "⌜")
	msg = strings.ReplaceAll(msg, "]", "⌟")
	msg = strings.ReplaceAll(msg, "(", "❪")
	msg = strings.ReplaceAll(msg, ")", "❫")

	color := "green"
	if isError {
		color = "crimson"
	}
	formatted := fmt.Sprintf("[%.200s](fg:%s,bg:)", msg, color)

	srv.lock.Lock()
	defer srv.lock.Unlock()
	if srv.stopping {
		return
	}
	srv.msg_buff.LogEntries = append(srv.msg_buff.LogEntries, formatted)
	if len(srv.msg_buff.LogEntries) > maxMonitorLogs {
		copy(srv.msg_buff.LogEntries, srv.msg_buff.LogEntries[len(srv.msg_buff.LogEntries)-maxMonitorLogs:])
		srv.msg_buff.LogEntries = srv.msg_buff.LogEntries[:maxMonitorLogs]
	}
	srv.publishLocked(SrvMsg{Type: "log", LogEntries: []string{formatted}})
}

func (srv *UnixServer) unixSendProgress(sent, total uint64, elapsed time.Duration, buffUnread, buffSize int) {
	srv.lock.Lock()
	defer srv.lock.Unlock()
	if srv.stopping {
		return
	}
	srv.msg_buff.SentBytes = sent
	srv.msg_buff.TotalBytes = total
	srv.msg_buff.ElapsedTime = elapsed
	srv.msg_buff.BuffUnread = uint64(max(buffUnread, 0))
	srv.msg_buff.BuffSize = uint64(max(buffSize, 0))
	srv.publishLocked(SrvMsg{
		Type:        "progress",
		SentBytes:   sent,
		TotalBytes:  total,
		ElapsedTime: elapsed,
		BuffUnread:  srv.msg_buff.BuffUnread,
		BuffSize:    srv.msg_buff.BuffSize,
	})
}

func (srv *UnixServer) TuiSetSnapshotName(name string) {
	srv.lock.Lock()
	defer srv.lock.Unlock()
	if srv.stopping {
		return
	}
	srv.msg_buff.SnapshotMessage = name
	srv.publishLocked(SrvMsg{Type: "snapshot", SnapshotMessage: name})
}

func (srv *UnixServer) TuiCountProgressPrinter(bytes uint64, lastProgress *time.Time, start time.Time) {
	now := time.Now()
	if !lastProgress.IsZero() && now.Sub(*lastProgress) < time.Second {
		return
	}
	*lastProgress = now
	elapsed := time.Since(start)
	if elapsed < time.Millisecond {
		return
	}
	srv.lock.Lock()
	defer srv.lock.Unlock()
	if srv.stopping {
		return
	}
	srv.msg_buff.SentBytes = bytes
	srv.msg_buff.TotalBytes = 0
	srv.msg_buff.ElapsedTime = elapsed
	srv.publishLocked(SrvMsg{
		Type:        "progress",
		SentBytes:   bytes,
		ElapsedTime: elapsed,
	})
}

func NewUnixServer(socketPath string, btrfsCallbacks *[]btrfs.SendProgressCallback) (*UnixServer, error) {
	if socketPath == "" {
		return nil, fmt.Errorf("monitor socket path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0750); err != nil {
		return nil, fmt.Errorf("create monitor socket directory: %w", err)
	}
	if err := removeStaleMonitorSocket(socketPath); err != nil {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on monitor socket %q: %w", socketPath, err)
	}
	listener.SetUnlinkOnClose(true)
	if err := os.Chmod(socketPath, monitorSocketMode); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("set monitor socket permissions: %w", err)
	}

	btrfsbackupGroup, err := user.LookupGroup("btrfsbackup")
	if err == nil {
		gid, err := strconv.Atoi(btrfsbackupGroup.Gid)
		if err != nil {
			stdio.ErrPrintfl("Failed to parse btrfsbackup group GID: %v. Monitor socket will be owned by the current user only.", err)
			gid = os.Getgid()
		}

		if err := os.Chown(socketPath, os.Getuid(), gid); err != nil {
			stdio.ErrPrintfl("Failed to set group ownership of monitor socket: %v. Monitor socket will be owned by the current user only.", err)
		}
	} else {
		stdio.ErrPrintfl("Failed to lookup btrfsbackup group: %v. Monitor socket will be owned by the current user only.", err)
	}

	stdout, stderr := stdio.GetPairPointer()

	originalStdout, originalStderr := *stdout, *stderr
	stdoutRead, stdoutPipe := io.Pipe()
	stderrRead, stderrPipe := io.Pipe()
	srv := &UnixServer{
		unix_path:      socketPath,
		unix_listen:    listener,
		clients:        make(map[*monitorClient]struct{}),
		msg_buff:       SrvMsg{Type: "state", LogEntries: make([]string, 0, maxMonitorLogs)},
		stdoutPipe:     stdoutPipe,
		stderrPipe:     stderrPipe,
		originalStdout: originalStdout,
		originalStderr: originalStderr,
	}
	*btrfsCallbacks = append(*btrfsCallbacks, srv.unixSendProgress)

	fmt.Fprintln(originalStdout, "Redirecting stdout/stderr to log list and system journal...")
	stdout_new := io.MultiWriter(originalStdout, stdoutPipe)
	stderr_new := io.MultiWriter(originalStderr, stderrPipe)

	stdio.RedirectStdoutStderr(stdout_new, stderr_new)

	fmt.Fprintln(originalStdout, "Starting log scanners...")

	srv.scanners.Add(2)
	go srv.scanLog(stdoutRead, false)
	go srv.scanLog(stderrRead, true)
	go srv.doListen()
	return srv, nil
}

func removeStaleMonitorSocket(socketPath string) error {
	info, err := os.Lstat(socketPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect monitor socket path: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("monitor socket path %q exists and is not a socket", socketPath)
	}

	conn, err := net.DialTimeout("unix", socketPath, 250*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("monitor socket %q is already in use", socketPath)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("check existing monitor socket %q: %w", socketPath, err)
	}
	if err := os.Remove(socketPath); err != nil {
		return fmt.Errorf("remove stale monitor socket %q: %w", socketPath, err)
	}
	return nil
}

func (srv *UnixServer) scanLog(input *io.PipeReader, isError bool) {
	defer srv.scanners.Done()
	defer input.Close()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		srv.LogMessage(scanner.Text(), isError)
	}
	if err := scanner.Err(); err != nil {
		srv.LogMessage(err.Error(), true)
		_, _ = io.Copy(io.Discard, input)
	}
}
