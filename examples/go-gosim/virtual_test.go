//go:build sim

package gosim_test

import (
	"io"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/chucklehead-dev/gosim"
	"github.com/chucklehead-dev/gosim/gosimruntime"
)

func TestGosimVirtualTime(t *testing.T) {
	start := time.Now()
	time.Sleep(90 * time.Second)
	if elapsed := time.Since(start); elapsed != 90*time.Second {
		t.Fatalf("virtual sleep elapsed %v, want 90s", elapsed)
	}
}

// Both outcomes are legal, but Tear must be able to record which one won.
func TestReadySelect(t *testing.T) {
	first, second := make(chan int, 1), make(chan int, 1)
	first <- 1
	second <- 2
	select {
	case <-first:
		gosimruntime.Emit("first")
	case <-second:
		gosimruntime.Emit("second")
	}
	if len(first)+len(second) != 1 {
		t.Fatal("select did not consume exactly one message")
	}
}

func TestGosimVirtualNet(t *testing.T) {
	const (
		serverAddr = "10.9.0.1"
		clientAddr = "10.9.0.2"
	)

	server := gosim.NewMachine(gosim.MachineConfig{
		Label: "server",
		Addr:  netip.MustParseAddr(serverAddr),
		MainFunc: func() {
			ln, err := net.Listen("tcp", serverAddr+":1234")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()

			conn, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			request := make([]byte, 4)
			if _, err := io.ReadFull(conn, request); err != nil {
				t.Fatal(err)
			}
			if string(request) != "ping" {
				t.Fatalf("server got %q, want ping", request)
			}
			if _, err := conn.Write([]byte("pong")); err != nil {
				t.Fatal(err)
			}
		},
	})

	client := gosim.NewMachine(gosim.MachineConfig{
		Label: "client",
		Addr:  netip.MustParseAddr(clientAddr),
		MainFunc: func() {
			time.Sleep(time.Second)
			// Tear selects this fault, along with the runnable goroutine order.
			if gosimruntime.Choose("fault.disconnect", 2) == 1 {
				if err := gosim.SetConnected(clientAddr, serverAddr, false); err != nil {
					t.Fatal(err)
				}
				if conn, err := net.DialTimeout("tcp", serverAddr+":1234", time.Second); err == nil {
					conn.Close()
					t.Fatal("disconnected client reached the server")
				}
				if err := gosim.SetConnected(clientAddr, serverAddr, true); err != nil {
					t.Fatal(err)
				}
				gosimruntime.Emit("restored simulated link")
			}

			conn, err := net.Dial("tcp", serverAddr+":1234")
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			if _, err := conn.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			reply := make([]byte, 4)
			if _, err := io.ReadFull(conn, reply); err != nil {
				t.Fatal(err)
			}
			if string(reply) != "pong" {
				t.Fatalf("client got %q, want pong", reply)
			}
		},
	})

	server.Wait()
	client.Wait()
}

func TestGosimVirtualDiskCrashStates(t *testing.T) {
	if wd, err := os.Getwd(); err != nil || wd != "/app" {
		t.Fatalf("simulated working directory = %q, err %v; want /app", wd, err)
	}

	const name = "gosim-virtual.txt"
	if err := os.WriteFile(name, []byte("virtual"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != "virtual" {
		t.Fatalf("read back %q, err %v; want virtual", got, err)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}

	// An unflushed write has several recoverable disk states, exposed through
	// Gosim's deterministic disk-crash iterator.
	machine := gosim.NewSimpleMachine(func() {
		f, err := os.OpenFile("crash.txt", os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := f.Write([]byte("x")); err != nil {
			t.Error(err)
		}
		if err := f.Close(); err != nil {
			t.Error(err)
		}
		gosim.CurrentMachine().Crash()
	})
	machine.Wait()

	states := 0
	for crashed := range machine.IterDiskCrashStates(func() {
		_, _ = os.ReadFile("crash.txt")
	}) {
		crashed.Wait()
		states++
	}
	if states < 2 {
		t.Fatalf("unflushed write exposed %d crash state(s), want at least 2", states)
	}
}
