package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nhlmg93/verify/hosts/go"
)

func TestPaymentsRequireLoopback(t *testing.T) {
	for _, url := range []string{"", "http://payments.invalid:80", "http://192.0.2.1:80"} {
		if _, err := openCheckout(&host.Context{URLs: map[string]string{"payments": url}}); err == nil {
			t.Errorf("accepted payments URL %q", url)
		}
	}
}

func TestPaymentCallFailures(t *testing.T) {
	wrongAmount := host.Call{Service: "payments", Method: "POST", Path: "/authorize", Body: json.RawMessage(`{"cents":5}`)}
	for _, tc := range []struct {
		awaiting bool
		calls    []host.Call
		failure  string
	}{
		{false, []host.Call{wrongAmount}, "no-open-payment"},
		{true, nil, "one-open-payment"},
		{true, []host.Call{{Path: "/unexpected"}}, "payment-request"},
		{true, []host.Call{wrongAmount}, "payment-body"},
	} {
		err := checkPaymentCalls(tc.calls, tc.awaiting)
		var failure *host.Failure
		if !errors.As(err, &failure) || failure.Name != tc.failure {
			t.Errorf("want %s, got %v", tc.failure, err)
		}
	}
}

func largePaymentResponse(t *testing.T, approved bool, minBytes int) []byte {
	t.Helper()
	prefix := []byte(fmt.Sprintf(`{"approved":%t,"padding":"`, approved))
	suffix := []byte(`"}`)
	pad := minBytes - len(prefix) - len(suffix)
	if pad < 0 {
		t.Fatalf("large payment response %d bytes cannot hold its JSON wrapper", minBytes)
	}
	body := make([]byte, 0, len(prefix)+pad+len(suffix))
	body = append(body, prefix...)
	body = append(body, bytes.Repeat([]byte("x"), pad)...)
	body = append(body, suffix...)
	header := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(body))
	return append([]byte(header), body...)
}

func TestLargePaymentReplyDrainsBeforeSettle(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	response := largePaymentResponse(t, true, 12<<20)
	wrote := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			wrote <- err
			return
		}
		defer conn.Close()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			wrote <- err
			return
		}
		_ = req.Body.Close()
		_, err = conn.Write(response)
		wrote <- err
	}()

	app := checkout{paymentsURL: "http://" + ln.Addr().String(), status: "ready"}
	if _, err := app.handle("Pay"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatalf("write large payment reply: %v", err)
		}
	case <-time.After(5 * time.Second):
		_ = app.closePayment()
		<-wrote
		t.Fatal("12MiB payment reply blocked while the app waited for Settle")
	}
	if err := app.receivePayment(); err != nil {
		t.Fatal(err)
	}
	if app.status != "paid" {
		t.Fatalf("status = %q, want paid", app.status)
	}
}

func TestClosePendingPaymentClosesConnectionAndReader(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{})
	serverDone := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			serverDone <- err
			return
		}
		defer conn.Close()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			serverDone <- err
			return
		}
		_ = req.Body.Close()
		close(accepted)
		var b [1]byte
		_, err = conn.Read(b[:])
		serverDone <- err
	}()

	app := checkout{paymentsURL: "http://" + ln.Addr().String(), status: "ready"}
	if _, err := app.handle("Pay"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("payment request was not sent")
	}
	closed := make(chan error, 1)
	go func() { closed <- app.closePayment() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close pending payment: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closePayment blocked waiting for an unanswered reader")
	}
	select {
	case err := <-serverDone:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("server read after close = %v, want EOF", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not see the pending payment connection close")
	}
}

func TestServiceWithTear(t *testing.T) {
	tear := os.Getenv("TEAR_BIN")
	if tear == "" {
		tear = filepath.Join("..", "..", "target", "debug", "tear")
		if _, err := os.Stat(tear); os.IsNotExist(err) {
			t.Skip("build tear-cli or set TEAR_BIN to run the CLI test")
		}
	}
	binary := filepath.Join(t.TempDir(), "go-service")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build go-service: %v\n%s", err, out)
	}

	type step struct {
		Step     checkoutAction
		Snapshot string
	}
	type report struct {
		Status    string
		Identical bool
		Passed    int
		Steps     []step
		Failure   struct {
			Kind          struct{ Phase, Name, Expected, Observed string }
			ReplayToken   string
			UnshrunkSteps int
			Steps         []step
		}
	}
	run := func(exitCode int, flags ...string) report {
		t.Helper()
		args := []string{"test", "--host", strconv.Quote(binary), "--test", serviceTest.ID, "--json"}
		cmd := exec.Command(tear, append(args, flags...)...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitCode {
			t.Fatalf("%s: %v, want exit %d\n%s", cmd, err, exitCode, out)
		}
		var r report
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, out)
		}
		return r
	}

	found := run(1, "--plant-bug", "--seed", "23", "--runs", "1").Failure
	want := []step{
		{checkoutAction{Checkout: "Pay"}, "authorizing"},
		{checkoutAction{Checkout: "Cancel"}, "cancelled"},
		{checkoutAction{Payments: &paymentReply{Call: "payments#1", Approved: true}}, "paid"},
	}
	if found.Kind.Phase != "check" || found.Kind.Name != "checkout-status" ||
		found.Kind.Expected != "cancelled" || found.Kind.Observed != "paid" ||
		found.UnshrunkSteps <= len(want) || !reflect.DeepEqual(found.Steps, want) {
		t.Fatalf("expected shrunk late approval failure, got %+v", found)
	}

	record := t.TempDir()
	replay := run(1, "--plant-bug", "--replay", found.ReplayToken, "--twice", "--record", record)
	if !replay.Identical || replay.Failure.Kind != found.Kind || !reflect.DeepEqual(replay.Steps, want) {
		t.Fatalf("planted replay: %+v", replay)
	}
	checkPaymentRecording(t, record)

	fixed := run(0, "--fixed", "--replay", found.ReplayToken, "--twice")
	want[2].Snapshot = "cancelled"
	if fixed.Status != "pass" || !fixed.Identical || !reflect.DeepEqual(fixed.Steps, want) {
		t.Fatalf("fixed replay: %+v", fixed)
	}
	if batch := run(0, "--fixed", "--seed", "23", "--runs", "50"); batch.Passed != 50 {
		t.Fatalf("fixed batch: %+v", batch)
	}
}

// Verify the runner actually delivered both sides of the HTTP exchange.
func checkPaymentRecording(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Steps []struct {
			Exchanges []struct{ Kind, Method, URL, Conn, Preview string }
		}
	}
	if err := json.Unmarshal(data, &manifest); err != nil || len(manifest.Steps) != 3 {
		t.Fatalf("unexpected recording: %v\n%s", err, data)
	}
	x := manifest.Steps[2].Exchanges
	if len(x) != 2 || x[0].Kind != "request" || x[0].Method != "POST" || x[0].URL != "/authorize" ||
		x[0].Conn != "payments#1" || x[1].Conn != x[0].Conn || x[1].Kind != "response" ||
		!strings.Contains(x[1].Preview, `{"approved":true}`) {
		t.Fatalf("expected payments#1 authorization and approval, got %+v", x)
	}
}
