package sysd

import (
	"fmt"
	"os"

	"github.com/godbus/dbus/v5"
)

type LogindInhibitor struct {
	conn *dbus.Conn
	obj  dbus.BusObject
	file *os.File
}

func (i *LogindInhibitor) Close() error {
	if i.file == nil {
		return fmt.Errorf("logind_inhibitor: file is nil")
	}
	return i.file.Close()
}

func CreateLogindInhibitor() (*LogindInhibitor, error) {
	li := new(LogindInhibitor)
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	li.conn = conn
	if !conn.SupportsUnixFDs() {
		return nil, fmt.Errorf("logind_inhibitor: Unix file descriptors are not supported")
	}
	li.obj = conn.Object("org.freedesktop.login1", "/org/freedesktop/login1")
	call := li.obj.Call(
		"org.freedesktop.login1.Manager.Inhibit",
		0,
		"shutdown:sleep",
		"BtrfsBackup",
		"Backup in progress",
		"block",
	)
	if call.Err != nil {
		return nil, call.Err
	}
	var fd dbus.UnixFD = 0
	if err := call.Store(&fd); err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "logind_inhibitor")
	li.file = file
	if file == nil {
		return nil, fmt.Errorf("logind_inhibitor: failed to create file from fd %d", fd)
	}
	return li, nil
}
