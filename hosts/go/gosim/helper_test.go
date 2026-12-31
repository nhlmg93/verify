package gosim

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

const (
	helperEnv   = "GOSIM_TEST_HELPER"
	namesEnv    = "GOSIM_TEST_NAMES"
	defaultTest = "TestOne"
)

// TestMain doubles as the scripted -metatest child used by the tests. The real
// helper is a translated Gosim binary; this keeps these tests pure stdlib and
// independent of the application translator.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "-metatest" {
		os.Exit(helperMain())
	}
	os.Exit(m.Run())
}

type helperRequest struct {
	Test     string
	Seed     int64
	ExtraEnv []string
	Remote   bool
}

type helperConn struct {
	in  *bufio.Reader
	out *json.Encoder
}

func (h helperConn) read(dest any) error {
	line, err := h.in.ReadBytes('\n')
	if err != nil {
		return err
	}
	return json.NewDecoder(bytes.NewReader(line)).Decode(dest)
}

func (h helperConn) write(value any) error {
	return h.out.Encode(value)
}

func helperNames() (any, error) {
	raw := os.Getenv(namesEnv)
	if raw == "" {
		raw = `["TestTwo","TestOne"]`
	}
	var names any
	err := json.Unmarshal([]byte(raw), &names)
	return names, err
}

func helperSuccess(h helperConn, req helperRequest) int {
	if err := h.write(map[string]any{"Result": map[string]any{"Failed": false, "Seed": req.Seed}}); err != nil {
		fmt.Fprintln(os.Stderr, "helper write:", err)
		return 1
	}
	return 0
}

func helperResult(h helperConn, req helperRequest, failed bool, errText string, log []byte) int {
	result := map[string]any{"Failed": failed, "Seed": req.Seed}
	if errText != "" {
		result["Err"] = errText
	}
	if log != nil {
		result["LogOutput"] = log
	}
	if err := h.write(map[string]any{"Result": result}); err != nil {
		fmt.Fprintln(os.Stderr, "helper write:", err)
		return 1
	}
	return 0
}

func helperMain() int {
	script := os.Getenv(helperEnv)
	if script == "" {
		script = "ok"
	}
	h := helperConn{in: bufio.NewReader(os.Stdin), out: json.NewEncoder(os.Stdout)}
	var req helperRequest
	if err := h.read(&req); err != nil {
		fmt.Fprintln(os.Stderr, "helper read:", err)
		return 1
	}
	switch script {
	case "silent-exit":
		return 0
	case "stderr-exit":
		fmt.Fprintln(os.Stderr, "helper exploded")
		return 3
	case "hang", "hang-stderr":
		if script == "hang-stderr" {
			fmt.Fprintln(os.Stderr, "helper stalled")
		}
		_ = h.read(new(helperRequest))
		return 0
	case "bad-list-json":
		fmt.Fprintln(os.Stdout, `{not json`)
		return 0
	case "partial-list-json":
		fmt.Fprint(os.Stdout, `["TestOne"`)
		return 0
	case "bad-list-field":
		fmt.Fprintln(os.Stdout, `{"Unknown":1}`)
		return 0
	case "bad-list-trailing":
		fmt.Fprintln(os.Stdout, `["TestOne"] ["TestTwo"]`)
		return 0
	}
	if req.Test != "listtests" {
		fmt.Fprintf(os.Stderr, "helper expected listtests, got %q\n", req.Test)
		return 1
	}
	names, err := helperNames()
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper names:", err)
		return 1
	}
	if err := h.write(names); err != nil {
		fmt.Fprintln(os.Stderr, "helper write:", err)
		return 1
	}
	// When the test only lists tests, the parent kills this process here. An
	// EOF while waiting for the run request is therefore normal.
	if err := h.read(&req); err != nil {
		return 0
	}
	switch script {
	case "ok":
		if err := h.write(map[string]any{"Emit": "hello"}); err != nil {
			return 1
		}
		return helperSuccess(h, req)
	case "emit-many":
		if err := h.write(map[string]any{"Emit": "first"}); err != nil {
			return 1
		}
		if err := h.write(map[string]any{"Emit": "second"}); err != nil {
			return 1
		}
		return helperSuccess(h, req)
	case "echo-env":
		raw, err := json.Marshal(map[string]any{
			"test": req.Test, "seed": req.Seed, "env": req.ExtraEnv, "remote": req.Remote,
		})
		if err != nil {
			return 1
		}
		if err := h.write(map[string]any{"Emit": string(raw)}); err != nil {
			return 1
		}
		return helperSuccess(h, req)
	case "choose":
		if err := h.write(map[string]any{"Choose": map[string]any{"Kind": "task", "N": 3}}); err != nil {
			return 1
		}
		var reply struct{ Value int }
		if err := h.read(&reply); err != nil {
			fmt.Fprintln(os.Stderr, "helper reply:", err)
			return 1
		}
		if reply.Value < 0 || reply.Value >= 3 {
			fmt.Fprintf(os.Stderr, "helper got out-of-range choice %d\n", reply.Value)
			return 1
		}
		if err := h.write(map[string]any{"Emit": fmt.Sprint(reply.Value)}); err != nil {
			return 1
		}
		return helperSuccess(h, req)
	case "emits-huge":
		_ = h.write(map[string]any{"Emit": strings.Repeat("x", maxEmittedBytes)})
		return 0
	case "emit-cumulative":
		chunk := strings.Repeat("x", 600*1024)
		_ = h.write(map[string]any{"Emit": chunk})
		_ = h.write(map[string]any{"Emit": chunk})
		return 0
	case "fail-assert":
		_ = h.write(map[string]any{"Emit": "progress"})
		log := `{"level":"ERROR","msg":"stale update","source":{"file":"/work/sim_test.go","line":42}}` + "\n"
		return helperResult(h, req, true, "test failed", []byte(log))
	case "fail-panic":
		return helperResult(h, req, true, "panic: boom\ngoroutine 1 [running]:", []byte("panic output\n"))
	case "fail-plain":
		return helperResult(h, req, true, "", []byte("  plain failure note \n"))
	case "skip-matching":
		return helperResult(h, req, false, "", []byte("\n--- SKIP: "+req.Test+" (0.00s)\n"))
	case "skip-other":
		return helperResult(h, req, false, "", []byte("\n--- SKIP: "+req.Test+"Extra (0.00s)\n"))
	case "missing-seed":
		_ = h.write(map[string]any{"Result": map[string]any{"Failed": false}})
		return 0
	case "wrong-seed":
		_ = h.write(map[string]any{"Result": map[string]any{"Failed": false, "Seed": req.Seed + 1}})
		return 0
	case "success-with-err":
		return helperResult(h, req, false, "stale error", nil)
	case "silent-run":
		return 0
	case "stderr-run-exit":
		fmt.Fprintln(os.Stderr, "run failed loudly")
		return 0
	case "bad-run-json":
		fmt.Fprintln(os.Stdout, `{not json`)
		return 0
	case "partial-run":
		fmt.Fprint(os.Stdout, `{"Result":`)
		return 0
	case "trailing-run":
		fmt.Fprintln(os.Stdout, `{"Emit":"x"}{"Emit":"y"}`)
		return 0
	case "unknown-field":
		fmt.Fprintln(os.Stdout, `{"Emit":"x","Extra":true}`)
		return 0
	case "empty-message":
		_ = h.write(map[string]any{})
		return 0
	case "multiple-message":
		_ = h.write(map[string]any{"Emit": "x", "Result": map[string]any{"Failed": false, "Seed": req.Seed}})
		return 0
	case "missing-failed":
		_ = h.write(map[string]any{"Result": map[string]any{"Seed": req.Seed}})
		return 0
	case "result-fail-no-err":
		return helperResult(h, req, true, "", []byte("details"))
	default:
		fmt.Fprintf(os.Stderr, "unknown helper script %q\n", script)
		return 1
	}
}
