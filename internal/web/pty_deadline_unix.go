//go:build unix

package web

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// creack/pty opens a blocking descriptor. A background process that stops
// consuming a paste must not hold session write admission indefinitely.
// Register a nonblocking duplicate with Go's poller before any reader starts.
func deadlinePTY(original *os.File) (*os.File, error) {
	defer func() { _ = original.Close() }()
	fd, err := unix.Dup(int(original.Fd()))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	f := os.NewFile(uintptr(fd), original.Name())
	if err := f.SetWriteDeadline(time.Time{}); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
