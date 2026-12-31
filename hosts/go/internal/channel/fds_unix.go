//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package channel

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func openFDs(r, w int) (*Conn, error) {
	mode := syscall.O_RDONLY
	if r == w {
		mode = syscall.O_RDWR
	}
	in, readErr := channelFile(r, mode)
	out := in
	var writeErr error
	if w != r {
		out, writeErr = channelFile(w, syscall.O_WRONLY)
	}
	closePair := func() error {
		var rerr, werr error
		if in != nil && r > 2 {
			rerr = in.Close()
		}
		if out != nil && w > 2 && w != r {
			werr = out.Close()
		}
		return errors.Join(rerr, werr)
	}
	if err := errors.Join(readErr, writeErr); err != nil {
		closePair()
		return nil, fmt.Errorf("TEAR_CHANNEL_FDS: %w", err)
	}
	conn := New(in, out)
	conn.closeTransport = closePair
	return conn, nil
}

// os.NewFile alone doesn't check whether the descriptor is open. Check before
// taking ownership so a stale number cannot later close a newly opened file.
func channelFile(fd, wantMode int) (*os.File, error) {
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, fmt.Errorf("inspect fd %d: %w", fd, err)
	}
	// A missing inherited pipe may have had its number reused by Go's netpoller.
	switch stat.Mode & syscall.S_IFMT {
	case syscall.S_IFIFO, syscall.S_IFSOCK, syscall.S_IFREG, syscall.S_IFCHR:
	default:
		return nil, fmt.Errorf("fd %d is not a channel stream", fd)
	}
	var file *os.File
	if fd <= 2 {
		file = []*os.File{os.Stdin, os.Stdout, os.Stderr}[fd]
	} else {
		file = os.NewFile(uintptr(fd), "tear channel")
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, syscall.FD_CLOEXEC); errno != 0 {
		return file, fmt.Errorf("set close-on-exec for fd %d: %w", fd, errno)
	}
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	if errno != 0 {
		return file, fmt.Errorf("get flags for fd %d: %w", fd, errno)
	}
	if mode := int(flags) & syscall.O_ACCMODE; mode != syscall.O_RDWR && mode != wantMode {
		return file, fmt.Errorf("wrong access mode for fd %d", fd)
	}
	return file, nil
}
