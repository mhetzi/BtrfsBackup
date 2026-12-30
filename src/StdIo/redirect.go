package stdio

import (
	"fmt"
	"io"
	"os"
	"sync"
)

var stdoutWriter io.Writer = os.Stdout
var stderrWriter io.Writer = os.Stderr
var ioLock = sync.Mutex{}

// RedirectStdoutStderr redirects stdout and stderr to the provided writers.

func RedirectStdoutStderr(stdout, stderr io.Writer) {
	ioLock.Lock()
	defer ioLock.Unlock()

	stdoutWriter = stdout
	stderrWriter = stderr
}

// GetStdout returns the current stdout writer.
func GetStdout() io.Writer {
	ioLock.Lock()
	defer ioLock.Unlock()

	return stdoutWriter
}

// GetStderr returns the current stderr writer.
func GetStderr() io.Writer {
	ioLock.Lock()
	defer ioLock.Unlock()

	return stderrWriter
}

func GetPairPointer() (stdout, stderr *io.Writer) {
	stdout = &stdoutWriter
	stderr = &stderrWriter
	return
}

func OutPrintf(format string, stuff ...any) (n int, e error) {
	ioLock.Lock()
	defer ioLock.Unlock()

	return fmt.Fprintf(stdoutWriter, format, stuff...)
}

func ErrPrintf(format string, stuff ...any) (n int, e error) {
	ioLock.Lock()
	defer ioLock.Unlock()

	return fmt.Fprintf(stderrWriter, format, stuff...)
}

func OutPrintfl(format string, stuff ...any) (n int, e error) {
	return OutPrintf(format+"\n", stuff...)
}
func ErrPrintfl(format string, stuff ...any) (n int, e error) {
	return OutPrintf(format+"\n", stuff...)
}
