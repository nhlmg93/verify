// Package channel transports tear host protocol v4 frames over pipes and local sockets.
package channel

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

// Conn supports one frame reader and concurrent frame writers on a warm host channel.
type Conn struct {
	lines   *bufio.Scanner
	chunks  reassembler
	readErr error

	writeMu  sync.Mutex
	out      io.Writer
	streamID uint64
	writeErr error

	closed         atomic.Bool
	closeTransport func() error
}

// New borrows both streams; the caller is responsible for closing them.
func New(in io.Reader, out io.Writer) *Conn {
	lines := bufio.NewScanner(in)
	// ScanLines removes LF or CRLF and accepts a final line at EOF.
	lines.Buffer(make([]byte, 4096), maxLineBytes+2)
	return &Conn{lines: lines, out: out}
}

// Close releases a socket or inherited descriptors once, never stdio or New's streams.
func (c *Conn) Close() error {
	if !c.closed.Swap(true) && c.closeTransport != nil {
		return c.closeTransport()
	}
	return nil
}

// Open consumes tear's channel environment before the app can launch children.
// A present but unusable channel is an error, never a reason to try the next one.
func Open() (*Conn, error) {
	fds, hasFDs := os.LookupEnv("TEAR_CHANNEL_FDS")
	addr, hasAddr := os.LookupEnv("TEAR_CHANNEL_ADDR")
	target, hasSocket := os.LookupEnv("TEAR_SOCKET")
	token := os.Getenv("TEAR_SOCKET_TOKEN")
	for _, key := range []string{"TEAR_SOCKET_TOKEN", "TEAR_CHANNEL_FDS", "TEAR_CHANNEL_ADDR", "TEAR_SOCKET"} {
		if err := os.Unsetenv(key); err != nil {
			return nil, fmt.Errorf("clear %s: %w", key, err)
		}
	}

	switch {
	case hasFDs:
		read, write, ok := strings.Cut(fds, ",")
		r, rerr := strconv.ParseUint(strings.TrimSpace(read), 10, 31)
		w, werr := strconv.ParseUint(strings.TrimSpace(write), 10, 31)
		if !ok || rerr != nil || werr != nil {
			return nil, errors.New("TEAR_CHANNEL_FDS: expected two non-negative descriptors (read,write)")
		}
		return openFDs(int(r), int(w))
	case hasAddr:
		conn, err := dialChannel(addr, nil)
		if err != nil {
			return nil, fmt.Errorf("TEAR_CHANNEL_ADDR: %w", err)
		}
		return conn, nil
	case hasSocket:
		conn, err := Dial(target, os.Getenv("TEAR_HOST"), token)
		if err != nil {
			return nil, fmt.Errorf("TEAR_SOCKET: %w", err)
		}
		return conn, nil
	default:
		return New(os.Stdin, os.Stdout), nil
	}
}

// Dial sends a host hello to a Unix socket or loopback TCP listener. An empty
// name means main; an empty token omits the field, without consulting the environment.
func Dial(target, name, token string) (*Conn, error) {
	if name == "" {
		name = "main"
	}
	// tear-run's host_link/socket.rs caps the hello separately, including LF.
	const maxHelloBytes = 64 << 10
	if len(name) > maxHelloBytes || len(token) > maxHelloBytes || !utf8.ValidString(name) || !utf8.ValidString(token) {
		return nil, errors.New("invalid host hello: expected bounded UTF-8 name and token")
	}
	var hello bytes.Buffer
	enc := json.NewEncoder(&hello)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(struct {
		Version int    `json:"v"`
		Hello   string `json:"hello"`
		Name    string `json:"name"`
		Token   string `json:"token,omitempty"`
	}{4, "host", name, token}); err != nil {
		return nil, err
	}
	if hello.Len() > maxHelloBytes {
		return nil, errors.New("host hello exceeds 64 KiB")
	}
	return dialChannel(target, hello.Bytes())
}

func dialChannel(target string, hello []byte) (*Conn, error) {
	network, address, err := parseTarget(target)
	if err != nil {
		return nil, err
	}
	if hello == nil && network != "tcp" {
		return nil, errors.New("expected a loopback TCP address")
	}
	socket, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	if tcp, ok := socket.(*net.TCPConn); ok {
		if err := tcp.SetNoDelay(true); err != nil {
			socket.Close()
			return nil, fmt.Errorf("set TCP_NODELAY: %w", err)
		}
	}
	if hello != nil {
		if err := writeLine(socket, hello); err != nil {
			socket.Close()
			return nil, fmt.Errorf("send host hello: %w", err)
		}
	}
	conn := New(socket, socket)
	conn.closeTransport = socket.Close
	return conn, nil
}

// parseTarget resolves localhost itself and returns only literal TCP addresses:
// a hostname lookup must never be able to redirect a dial-in credential.
func parseTarget(target string) (network, address string, err error) {
	if strings.TrimSpace(target) == "" || strings.ContainsRune(target, 0) {
		return "", "", errors.New("invalid channel target")
	}
	if path, ok := strings.CutPrefix(target, "unix://"); ok {
		if path == "" {
			return "", "", errors.New("unix:// target needs a path")
		}
		return "unix", "/" + strings.TrimPrefix(path, "/"), nil
	}
	text, tcp := strings.CutPrefix(target, "tcp://")
	text = strings.TrimSuffix(text, "/")
	colon := strings.LastIndexByte(text, ':')
	if !tcp && (namesPath(text) || colon < 0) {
		return "unix", target, nil
	}
	if colon <= 0 {
		return "", "", errors.New("TCP target needs host:port")
	}
	host := text[:colon]
	port, err := strconv.ParseUint(text[colon+1:], 10, 16)
	if err != nil || port == 0 {
		return "", "", errors.New("TCP target needs a port in 1-65535")
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if len(host) == len("localhost") && strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() || ip.Is4In6() || ip.Zone() != "" {
		return "", "", errors.New("TCP target must be loopback (127.0.0.1, localhost or [::1])")
	}
	return "tcp", netip.AddrPortFrom(ip, uint16(port)).String(), nil
}

// A path ending in :digits is still a path, including a Windows drive prefix.
func namesPath(text string) bool {
	drive := len(text) >= 2 && text[1] == ':' &&
		('a' <= text[0] && text[0] <= 'z' || 'A' <= text[0] && text[0] <= 'Z')
	return drive || strings.ContainsAny(text, `/\`) || strings.HasPrefix(text, ".") || strings.HasPrefix(text, "~")
}
