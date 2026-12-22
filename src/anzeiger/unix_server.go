package anzeiger

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"mhetzi/btrfsBackup/btrfs"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

type SrvMsg struct {
	SnapshotMessage string        `json:"snapshot_message,omitempty"`
	SentBytes       uint64        `json:"sent_bytes,omitempty"`
	TotalBytes      uint64        `json:"total_bytes,omitempty"`
	BuffUnread      uint64        `json:"buff_unread,omitempty"`
	BuffSize        uint64        `json:"buff_size,omitempty"`
	ElapsedTime     time.Duration `json:"elapsed_time,omitempty"`
	LogEntries      []string      `json:"log_entries,omitempty"`
	IsDeltaMessage  bool          `json:"is_delta_msg,omitempty"`
	Done            bool          `json:"done,omitempty"`
}

type UnixServer struct {
	unix_path   string
	unix_listen net.Listener
	lock        sync.Mutex

	accept_err error
	clients    []net.Conn

	msg_buff SrvMsg

	/* stdout and stderr are redirected to the log list */
	stdout, stderr *io.Writer
}

func (srv *UnixServer) doListen() {
	for {
		sock, err := srv.unix_listen.Accept()
		if err != nil {
			srv.lock.Lock()
			srv.accept_err = err
			srv.lock.Unlock()
			return
		}
		srv.lock.Lock()

		msg_data, err := json.Marshal(srv.msg_buff)
		if err != nil {
			fmt.Fprintf(*srv.stderr, "Cant marshal %v to json. Err %v", srv.msg_buff, err)
		} else {
			_, serr := sock.Write(msg_data)
			if serr != nil {
				fmt.Fprintf(*srv.stderr, "Cant sent to new client. Err %v", serr)
				sock.Close()
			} else {
				srv.clients = append(srv.clients, sock)
			}
		}
		srv.lock.Unlock()
	}
}

func (srv *UnixServer) Stop() {
	srv.lock.Lock()
	defer srv.lock.Unlock()

	*srv.stdout = os.Stdout
	*srv.stderr = os.Stderr

	msg := SrvMsg{
		Done: true,
	}
	msg_data, err := json.Marshal(msg)
	srv.unix_listen.Close()
	for _, client := range srv.clients {
		if err == nil {
			client.Write(msg_data)
		}
		client.Close()
	}
}

func (srv *UnixServer) broadCast(msg SrvMsg) {
	msg_data, err := json.Marshal(msg)
	for _, client := range srv.clients {
		if err != nil {
			client.Write(msg_data)
		}
	}
}

func (srv *UnixServer) LogMessage(msg string, err bool) {
	msg = strings.ReplaceAll(msg, "[", "⌜")
	msg = strings.ReplaceAll(msg, "]", "⌟")
	msg = strings.ReplaceAll(msg, "(", "❪")
	msg = strings.ReplaceAll(msg, ")", "❫")

	var color = "green"
	if err {
		color = "crimson"
	}
	fs := fmt.Sprintf("[%.200s](fg:%s,bg:)", msg, color)

	srv.lock.Lock()
	defer srv.lock.Unlock()
	srv.msg_buff.LogEntries = append(srv.msg_buff.LogEntries, fs)

	smsg := SrvMsg{
		LogEntries:     []string{fs},
		IsDeltaMessage: true,
	}
	srv.broadCast(smsg)
}

func (srv *UnixServer) unixSendProgress(sent, total uint64, elapsed time.Duration, buff_unread, buff_size int) {
	srv.lock.Lock()
	defer srv.lock.Unlock()
	srv.msg_buff.SentBytes = sent
	srv.msg_buff.TotalBytes = total
	srv.msg_buff.ElapsedTime = elapsed
	srv.msg_buff.BuffUnread = uint64(buff_unread)
	srv.msg_buff.BuffSize = uint64(buff_size)

	smsg := SrvMsg{
		SentBytes:      sent,
		TotalBytes:     total,
		ElapsedTime:    elapsed,
		BuffUnread:     uint64(buff_unread),
		BuffSize:       uint64(buff_unread),
		IsDeltaMessage: true,
	}
	srv.broadCast(smsg)
}

func (srv *UnixServer) TuiSetSnapshotName(name string) {
	srv.lock.Lock()
	defer srv.lock.Unlock()
	srv.msg_buff.SnapshotMessage = name
	smsg := SrvMsg{
		IsDeltaMessage:  true,
		SnapshotMessage: name,
	}
	srv.broadCast(smsg)
}

func (srv *UnixServer) TuiCountProgressPrinter(bytes uint64, lastProgress *time.Time, start time.Time) {
	now := time.Now()
	if !lastProgress.IsZero() && now.Sub(*lastProgress) < time.Second {
		return
	}
	*lastProgress = now
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.001 {
		return
	}
	srv.lock.Lock()
	defer srv.lock.Unlock()
	srv.msg_buff.SentBytes = bytes
	srv.msg_buff.ElapsedTime = time.Since(start)
}

func NewUnixServer(f string, stdout, stderr *io.Writer, btrfs_callbacks *[]btrfs.SendProgressCallback) (srv *UnixServer, err error) {
	err = nil
	srv = nil

	old_stdout := *stdout

	listener, err := net.Listen("unix", f)
	if err != nil {
		return
	}

	srv = &UnixServer{
		unix_path:   f,
		unix_listen: listener,
		msg_buff: SrvMsg{
			SnapshotMessage: "",
			SentBytes:       0,
			TotalBytes:      0,
			BuffUnread:      0,
			BuffSize:        0,
			ElapsedTime:     0,
			LogEntries:      make([]string, 2000),
			IsDeltaMessage:  false,
		},
		accept_err: nil,
		clients:    make([]net.Conn, 0, 4),
		lock:       sync.Mutex{},
	}

	*btrfs_callbacks = append(*btrfs_callbacks, srv.unixSendProgress)

	fmt.Fprint(*stdout, "Redirecting stdout/stderr to log list...\n")
	infoPipeRead, infoPipeWrite := io.Pipe()
	*stdout = infoPipeWrite
	errPipeRead, errPipeWrite := io.Pipe()
	*stderr = errPipeWrite
	srv.stdout = stdout
	srv.stderr = stderr

	fmt.Fprintln(old_stdout, "Starting Log Scanners...")
	go func() {
		infoScanner := bufio.NewScanner(infoPipeRead)
		for infoScanner.Scan() {
			srv.LogMessage(infoScanner.Text(), false)
		}
		if infoScanner.Err() != nil {
			srv.LogMessage(infoScanner.Err().Error(), false)
		}
	}()
	go func() {
		errScanner := bufio.NewScanner(errPipeRead)
		for errScanner.Scan() {
			srv.LogMessage(errScanner.Text(), true)
		}
		if errScanner.Err() != nil {
			srv.LogMessage(errScanner.Err().Error(), true)
		}
	}()

	go srv.doListen()
	return
}
