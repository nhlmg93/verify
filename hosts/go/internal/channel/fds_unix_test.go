//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package channel

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// Use a real exec boundary so no other Go File or finalizer owns the inherited ends.
func TestInheritedFDChannel(t *testing.T) {
	if os.Getenv("GO_TEST_TEAR_CHANNEL_CHILD") == "1" {
		c, err := Open()
		if err != nil {
			t.Fatal(err)
		}
		checkChannelEnvConsumed(t)
		for _, fd := range []uintptr{3, 4} {
			flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
			if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
				t.Fatalf("fd %d is not close-on-exec: %v", fd, errno)
			}
		}
		fmt.Println("app log")
		frame, err := c.ReadFrame()
		if err != nil || string(frame) != describe {
			t.Fatalf("request: %q, %v", frame, err)
		}
		if err := c.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		for _, fd := range []uintptr{3, 4} {
			if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0); errno != syscall.EBADF {
				t.Fatalf("leaked fd %d", fd)
			}
		}
		return
	}
	clearChannelEnv(t)
	input, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer send.Close()
	recv, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	defer recv.Close()
	if _, err := io.WriteString(send, describe+"\n"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInheritedFDChannel$")
	cmd.ExtraFiles = []*os.File{input, output}
	cmd.Env = append(os.Environ(), "GO_TEST_TEAR_CHANNEL_CHILD=1", "TEAR_CHANNEL_FDS= 3, 4 ",
		"TEAR_CHANNEL_ADDR=", "TEAR_SOCKET=", "TEAR_SOCKET_TOKEN=never-send")
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child failed: %v\n%s", err, log)
	}
	output.Close()
	if reply, err := io.ReadAll(recv); err != nil || string(reply) != describe+"\n" {
		t.Fatalf("private channel: %q, %v", reply, err)
	}
}

func TestOpenFDsRejectsReadOnlyDuplex(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	fd, err := syscall.Dup(int(r.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := openFDs(fd, fd); err == nil {
		c.Close()
		t.Fatal("accepted a read-only pipe as both directions")
	}
}

func TestOpenFDsClosesPartialPair(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	fd, err := syscall.Dup(int(r.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := openFDs(fd, 2147483647); err == nil {
		c.Close()
		t.Fatal("accepted missing write descriptor")
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0); errno != syscall.EBADF {
		t.Fatal("leaked read descriptor after a failed open")
	}
}
