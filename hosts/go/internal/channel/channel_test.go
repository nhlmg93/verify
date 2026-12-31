package channel

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func clearChannelEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"TEAR_CHANNEL_FDS", "TEAR_CHANNEL_ADDR", "TEAR_SOCKET", "TEAR_SOCKET_TOKEN", "TEAR_HOST"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
}

func checkChannelEnvConsumed(t *testing.T) {
	t.Helper()
	for _, k := range []string{"TEAR_CHANNEL_FDS", "TEAR_CHANNEL_ADDR", "TEAR_SOCKET", "TEAR_SOCKET_TOKEN"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("child could inherit %s", k)
		}
	}
}

func TestOpenRejectsBrokenPreferredChannel(t *testing.T) {
	for _, fds := range []string{"", "3", "-1,2", "3,", "1,2,3", "3,2147483648", "2147483646,2147483647"} {
		clearChannelEnv(t)
		t.Setenv("TEAR_CHANNEL_FDS", fds)
		t.Setenv("TEAR_CHANNEL_ADDR", "")
		t.Setenv("TEAR_SOCKET", "")
		t.Setenv("TEAR_SOCKET_TOKEN", "test-secret")
		if _, err := Open(); err == nil || !strings.Contains(err.Error(), "TEAR_CHANNEL_FDS") || strings.Contains(err.Error(), "test-secret") {
			t.Errorf("broken descriptors fell through or leaked credentials: %v", err)
		}
		checkChannelEnvConsumed(t)
	}
	for _, addr := range []string{"", "/tmp/not-tcp", "tcp://example.invalid:80", "127.0.0.1:not-a-port"} {
		t.Setenv("TEAR_CHANNEL_ADDR", addr)
		t.Setenv("TEAR_SOCKET", "")
		if _, err := Open(); err == nil || !strings.Contains(err.Error(), "TEAR_CHANNEL_ADDR") {
			t.Errorf("broken address fell through: %v", err)
		}
		checkChannelEnvConsumed(t)
	}
	t.Setenv("TEAR_SOCKET", "")
	t.Setenv("TEAR_SOCKET_TOKEN", "test-secret")
	if _, err := Open(); err == nil || !strings.Contains(err.Error(), "TEAR_SOCKET") || strings.Contains(err.Error(), "test-secret") {
		t.Errorf("broken socket fell through or leaked credentials: %v", err)
	}
	checkChannelEnvConsumed(t)
}

func TestLoopbackTargets(t *testing.T) {
	for input, want := range map[string]string{
		"tcp://LOCALHOST:80": "127.0.0.1:80", "127.1.2.3:123/": "127.1.2.3:123",
		"tcp://[::1]:80": "[::1]:80", "[0:0:0:0:0:0:0:1]:80": "[::1]:80",
	} {
		if network, address, err := parseTarget(input); err != nil || network != "tcp" || address != want {
			t.Errorf("%q: got %q %q, %v", input, network, address, err)
		}
	}
	for _, path := range []string{"/tmp/tear:1", "./a:1", ".tear:1", "~a:1", `D:\dir\tear:1`, "D:99999", "dir\\a:1", "tear.sock"} {
		if network, address, err := parseTarget(path); err != nil || network != "unix" || address != path {
			t.Errorf("%q: got %q %q, %v", path, network, address, err)
		}
	}
	// Swift's MobileHostTests reject ambiguous IPv4 and IPv4-mapped IPv6 too.
	for _, target := range []string{"", "unix://", "bad\x00path", "tcp://127.0.0.1", "127.0.0.1:0", "localhost:65536", ":80", "0.0.0.0:80", "tcp://D:1234", "0127.0.0.1:80", "127.00.0.1:80", "192.168.1.1:1", "tcp://example.com:80", "[::2]:9000", "[::ffff:127.0.0.1]:80", "[::1%lo]:80"} {
		if _, _, err := parseTarget(target); err == nil {
			t.Errorf("accepted target %q", target)
		}
	}
}

func TestHostChannelSockets(t *testing.T) {
	for _, tc := range []struct {
		name, network, hello string
	}{
		{"channel addr", "tcp", ""},
		{"socket env", "tcp", `{"v":4,"hello":"host","name":"main","token":"0a1b"}`},
		{"dial", "tcp", `{"v":4,"hello":"host","name":"api","token":"0a1b"}`},
		{"without token", "tcp", `{"v":4,"hello":"host","name":"api"}`},
		{"socket path", "unix", `{"v":4,"hello":"host","name":"ph\"one\\main","token":"tok\nen"}`},
		{"unix scheme", "unix", `{"v":4,"hello":"host","name":"api","token":"0a1b"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearChannelEnv(t)
			address := "127.0.0.1:0"
			if tc.network == "unix" {
				if runtime.GOOS == "windows" {
					t.Skip("Unix socket test")
				}
				address = filepath.Join(t.TempDir(), "tear:1")
			}
			listener, err := net.Listen(tc.network, address)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			target := listener.Addr().String()
			var c *Conn
			switch tc.name {
			case "channel addr":
				t.Setenv("TEAR_CHANNEL_ADDR", "tcp://"+strings.Replace(target, "127.0.0.1", "localhost", 1))
				t.Setenv("TEAR_SOCKET", "unusable")
				t.Setenv("TEAR_SOCKET_TOKEN", "never-send")
				c, err = Open()
			case "socket env", "socket path":
				t.Setenv("TEAR_SOCKET", target)
				t.Setenv("TEAR_SOCKET_TOKEN", "0a1b")
				if tc.network == "unix" {
					t.Setenv("TEAR_HOST", `ph"one\main`)
					t.Setenv("TEAR_SOCKET_TOKEN", "tok\nen")
				}
				c, err = Open()
			case "without token":
				t.Setenv("TEAR_SOCKET_TOKEN", "never-send")
				c, err = Dial(target, "api", "")
			default:
				c, err = Dial(tc.network+"://"+target, "api", "0a1b")
			}
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if tc.name != "without token" {
				checkChannelEnvConsumed(t)
			}
			peer, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(peer)
			if tc.hello != "" {
				if first, err := reader.ReadString('\n'); err != nil || first != tc.hello+"\n" {
					t.Fatalf("unexpected v4 hello: %q, %v", first, err)
				}
			}
			if _, err := io.WriteString(peer, describe+"\n"); err != nil {
				t.Fatal(err)
			}
			if frame, err := c.ReadFrame(); err != nil || string(frame) != describe {
				t.Fatalf("request: %q, %v", frame, err)
			}
			const reply = `{"v":4,"id":7,"ok":true}`
			if err := c.WriteFrame([]byte(reply)); err != nil {
				t.Fatal(err)
			}
			if line, err := reader.ReadString('\n'); err != nil || line != reply+"\n" {
				t.Fatalf("unexpected reply or extra hello: %q, %v", line, err)
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ReadByte(); err != io.EOF {
				t.Errorf("expected hangup, got %v", err)
			}
		})
	}
}

func TestHelloRejectsInvalidCredentials(t *testing.T) {
	for _, token := range []string{"test-secret\xff", strings.Repeat("test-secret\n", 5400)} {
		if _, err := Dial("", "api", token); err == nil || !strings.Contains(err.Error(), "hello") || strings.Contains(err.Error(), "test-secret") {
			t.Fatalf("invalid hello not rejected before dialing, or leaked token")
		}
	}
}

func TestStdioAndBorrowedStreamsStayOpen(t *testing.T) {
	clearChannelEnv(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = r, w
	stdio, err := Open()
	os.Stdin, os.Stdout = stdin, stdout
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Conn{stdio, New(r, w)} {
		if err := c.WriteFrame([]byte(describe)); err != nil {
			t.Fatal(err)
		}
		if frame, err := c.ReadFrame(); err != nil || string(frame) != describe {
			t.Fatalf("frame: %q, %v", frame, err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if err := c.WriteFrame([]byte(describe)); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("write after close: %v", err)
		}
		if _, err := c.ReadFrame(); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read after close: %v", err)
		}
		for _, f := range []*os.File{r, w} {
			if _, err := f.Stat(); err != nil {
				t.Fatalf("closed caller's stream: %v", err)
			}
		}
	}
}
