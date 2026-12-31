package gosim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{Binary: helperBinary(t), TestName: defaultTest, Timeout: 5 * time.Second}
}

func testContext(seed uint64, plan *schedule.Schedule) *host.Context {
	ctx := &host.Context{Seed: seed, Scheduler: new(schedule.Scheduler)}
	ctx.Scheduler.Begin(plan)
	return ctx
}

func TestRunPassesRequestEnvironment(t *testing.T) {
	cases := []struct {
		name      string
		seed      uint64
		bug       string
		wantBug   string
		input     any
		wantInput string
	}{
		{"planted bug", 42, "gosim", "1", map[string]int{"x": 1}, `{"x":1}`},
		{"fixed nil input", 7, "", "0", nil, "null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setScript(t, "echo-env")
			cfg := testConfig(t)
			cfg.Env = []string{"CUSTOM=value", "EMPTY=", "WITH_EQUALS=a=b"}
			ctx := testContext(tc.seed, nil)
			ctx.Bug = tc.bug
			result, err := cfg.Run(ctx, tc.input)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if result.Choices == nil || len(result.Choices) != 0 || result.Failure != "" || result.Message != "" {
				t.Fatalf("result = %+v", result)
			}
			if len(result.Emitted) != 1 {
				t.Fatalf("emitted = %v", result.Emitted)
			}
			var got struct {
				Test   string   `json:"test"`
				Seed   int64    `json:"seed"`
				Env    []string `json:"env"`
				Remote bool     `json:"remote"`
			}
			if err := json.Unmarshal([]byte(result.Emitted[0]), &got); err != nil {
				t.Fatalf("emitted request %q: %v", result.Emitted[0], err)
			}
			if got.Test != defaultTest || got.Seed != int64(tc.seed) || !got.Remote {
				t.Fatalf("request = %+v", got)
			}
			wantEnv := []string{
				"CUSTOM=value", "EMPTY=", "WITH_EQUALS=a=b",
				"VERIFY_SEED=" + strconv.FormatUint(tc.seed, 10),
				"VERIFY_INPUT=" + tc.wantInput,
				"VERIFY_PLANT_BUG=" + tc.wantBug,
			}
			if !slices.Equal(got.Env, wantEnv) {
				t.Fatalf("env = %v, want %v", got.Env, wantEnv)
			}
		})
	}
}

func TestRunValidatesContextEnvironmentAndInput(t *testing.T) {
	setScript(t, "echo-env")
	cfg := testConfig(t)
	if _, err := cfg.Run(nil, nil); err == nil || !strings.Contains(err.Error(), "missing trial scheduler or test name") {
		t.Fatalf("nil context = %v", err)
	}
	if _, err := cfg.Run(&host.Context{}, nil); err == nil || !strings.Contains(err.Error(), "missing trial scheduler or test name") {
		t.Fatalf("nil scheduler = %v", err)
	}
	noName := cfg
	noName.TestName = ""
	if _, err := noName.Run(testContext(1, nil), nil); err == nil || !strings.Contains(err.Error(), "missing trial scheduler or test name") {
		t.Fatalf("empty test name = %v", err)
	}
	for _, entry := range []string{"NOEQUALS", "=value", "VERIFY_SEED=1", "VERIFY_INPUT={}", "VERIFY_PLANT_BUG=1", "A\x00B=1"} {
		bad := cfg
		bad.Env = []string{entry}
		if _, err := bad.Run(testContext(1, nil), nil); err == nil || !strings.Contains(err.Error(), "invalid or reserved environment key") {
			t.Fatalf("env %q = %v", entry, err)
		}
	}
	badInput := cfg
	badInput.Env = nil
	if _, err := badInput.Run(testContext(1, nil), make(chan int)); err == nil || !strings.Contains(err.Error(), "encode input") {
		t.Fatalf("unencodable input = %v", err)
	}
}

func TestRunReportsProtocolErrorsAndTimeouts(t *testing.T) {
	cfg := testConfig(t)
	setScript(t, "wrong-seed")
	result, err := cfg.Run(testContext(1, nil), nil)
	if err == nil || !strings.Contains(err.Error(), "inconsistent result") {
		t.Fatalf("stale result = %v", err)
	}
	if result.Choices == nil {
		t.Fatal("result choices missing after protocol error")
	}

	setScript(t, "ok")
	missing := cfg
	missing.TestName = "Missing"
	if _, err := missing.Run(testContext(1, nil), nil); err == nil || !strings.Contains(err.Error(), `test "Missing" not found`) {
		t.Fatalf("wrong test name = %v", err)
	}

	setScript(t, "hang-stderr")
	slow := cfg
	slow.Timeout = 80 * time.Millisecond
	start := time.Now()
	_, err = slow.Run(testContext(1, nil), nil)
	if err == nil || !strings.Contains(err.Error(), "simulation exceeded 80ms") ||
		!strings.Contains(err.Error(), "deadline exceeded") || !strings.Contains(err.Error(), "helper stalled") {
		t.Fatalf("timeout = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestRunReportsFailureOriginsAndSkips(t *testing.T) {
	cases := []struct {
		name        string
		script      string
		wantFailure string
		wantMessage string
		wantErr     string
		wantEmitted []string
	}{
		{"assertion", "fail-assert", "gosim:sim_test.go:42", "stale update", "", []string{"progress"}},
		{"panic", "fail-panic", "gosim:panic: boom", "panic output", "", nil},
		{"plain failure", "fail-plain", "gosim:failed", "plain failure note", "", nil},
		{"skipped test", "skip-matching", "", "", "was skipped, not verified", nil},
		{"skip marker for another test", "skip-other", "", "", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setScript(t, tc.script)
			cfg := testConfig(t)
			result, err := cfg.Run(testContext(1, nil), nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Run error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if result.Failure != tc.wantFailure || result.Message != tc.wantMessage {
				t.Fatalf("failure = %q msg = %q, want %q / %q", result.Failure, result.Message, tc.wantFailure, tc.wantMessage)
			}
			if !slices.Equal(result.Emitted, tc.wantEmitted) {
				t.Fatalf("emitted = %v, want %v", result.Emitted, tc.wantEmitted)
			}
		})
	}
}

func TestFailureDetailsOriginsAndTruncation(t *testing.T) {
	failed := true
	cases := []struct {
		name        string
		result      testResult
		wantFailure string
		wantMessage string
	}{
		{
			"structured assertion",
			testResult{Failed: &failed, Err: "test failed", LogOutput: []byte("noise\n{\"level\":\"ERROR\",\"msg\":\"bad value\",\"source\":{\"file\":\"/work/pkg/sim_test.go\",\"line\":17}}\n")},
			"gosim:sim_test.go:17", "bad value",
		},
		{
			"assertion in translated package takes precedence over unrelated error log",
			testResult{Failed: &failed, Err: "test failed", LogOutput: []byte(`{"level":"ERROR","msg":"not the cause","source":{"file":"translated/a/check.go","line":17}}
{"level":"ERROR","method":"t.Fatal","msg":"stale","source":{"file":"translated/b/check.go","line":17}}`)},
			"gosim:b/check.go:17", "stale",
		},
		{
			"first structured error wins",
			testResult{Failed: &failed, LogOutput: []byte("{\"level\":\"ERROR\",\"msg\":\"first\",\"source\":{\"file\":\"a_test.go\",\"line\":2}}\n{\"level\":\"ERROR\",\"msg\":\"second\",\"source\":{\"file\":\"b_test.go\",\"line\":3}}\n")},
			"gosim:a_test.go:2", "first",
		},
		{
			"panic fallback",
			testResult{Failed: &failed, Err: "panic: boom\ngoroutine 1 [running]:", LogOutput: []byte("panic output\n")},
			"gosim:panic: boom", "panic output",
		},
		{
			"empty failure",
			testResult{Failed: &failed},
			"gosim:failed", "failed",
		},
		{
			"log without kind",
			testResult{Failed: &failed, LogOutput: []byte("  observed detail \n")},
			"gosim:failed", "observed detail",
		},
		{
			"overlong kind falls back",
			testResult{Failed: &failed, Err: strings.Repeat("x", 200) + "\nmore", LogOutput: []byte("note")},
			"gosim:failed", "note",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			failure, message := failureDetails(&tc.result)
			if failure != tc.wantFailure || message != tc.wantMessage {
				t.Fatalf("failureDetails = %q, %q; want %q, %q", failure, message, tc.wantFailure, tc.wantMessage)
			}
		})
	}

	long := "a" + strings.Repeat("é", 3000)
	failure, message := failureDetails(&testResult{Failed: &failed, Err: "boom", LogOutput: []byte(long)})
	if failure != "gosim:boom" || !utf8.ValidString(message) || !strings.HasSuffix(message, "…") || !strings.HasPrefix(message, "aé") {
		t.Fatalf("truncated failure = %q, %q", failure, message)
	}
	exact := strings.Repeat("a", 4096)
	_, message = failureDetails(&testResult{Failed: &failed, Err: "boom", LogOutput: []byte(exact)})
	if message != exact {
		t.Fatalf("exact 4096 message changed length %d", len(message))
	}
}

func TestTestsDiscoversSortedNamedModels(t *testing.T) {
	setScript(t, "ok")
	setNames(t, `["TestZ","TestA"]`)
	tests, err := Tests(helperBinary(t), 5*time.Second)
	if err != nil {
		t.Fatalf("Tests: %v", err)
	}
	if len(tests) != 2 {
		t.Fatalf("Tests returned %d models, want 2", len(tests))
	}
	for i, want := range []string{"TestA", "TestZ"} {
		test := tests[i]
		if test.ID != want || !slices.Equal(test.Hosts, []string{"simulation"}) ||
			test.MaxSteps != 1 || test.Bug != "gosim" || test.Open == nil {
			t.Fatalf("model %d = %+v, want ID %q", i, test, want)
		}
	}

	setNames(t, `["TestA","TestA"]`)
	if _, err := Tests(helperBinary(t), 5*time.Second); err == nil || !strings.Contains(err.Error(), "invalid or duplicate") {
		t.Fatalf("duplicate discovery = %v", err)
	}
	if _, err := Tests(helperBinary(t), -time.Second); err == nil || !strings.Contains(err.Error(), "require a test binary") {
		t.Fatalf("negative timeout discovery = %v", err)
	}
	if _, err := Tests("", time.Second); err == nil || !strings.Contains(err.Error(), "require a test binary") {
		t.Fatalf("empty binary discovery = %v", err)
	}
}

func TestRunUsesTrialSchedulerAndReplaysLabeledChoices(t *testing.T) {
	setScript(t, "choose")
	cfg := testConfig(t)
	replay := &schedule.Schedule{Replay: []schedule.ReplayDecision{{
		At: 0, Pick: 2, Among: []string{"task:0", "task:1", "task:2"}, Nth: 1,
	}}}
	ctx := testContext(11, replay)
	result, err := cfg.Run(ctx, nil)
	if err != nil {
		t.Fatalf("replayed Run: %v", err)
	}
	if !slices.Equal(result.Emitted, []string{"2"}) || !reflect.DeepEqual(result.Choices, map[string]int{"task": 1}) {
		t.Fatalf("replayed result = %+v", result)
	}
	log := ctx.Scheduler.Log()
	if len(log.Decisions) != 1 || log.Decisions[0].Pick != 2 || !slices.Equal(log.Decisions[0].Runnable, []string{"0", "1", "2"}) {
		t.Fatalf("decision log = %+v", log)
	}
	for id, want := range map[string]string{"0": "task:0", "1": "task:1", "2": "task:2"} {
		if log.Labels[id] != want {
			t.Fatalf("label %s = %q, want %q", id, log.Labels[id], want)
		}
	}

	run := func() (Result, schedule.Log) {
		ctx := testContext(11, &schedule.Schedule{Strategy: schedule.Random, Seed: 123})
		result, err := cfg.Run(ctx, nil)
		if err != nil {
			t.Fatalf("random Run: %v", err)
		}
		return result, ctx.Scheduler.Log()
	}
	firstResult, firstLog := run()
	secondResult, secondLog := run()
	if !reflect.DeepEqual(firstResult, secondResult) || !reflect.DeepEqual(firstLog, secondLog) {
		t.Fatalf("same seed differed: %+v %+v vs %+v %+v", firstResult, firstLog, secondResult, secondLog)
	}
}

type replyFrame struct {
	V, ID     int
	OK        *bool
	Result    json.RawMessage
	Events    json.RawMessage
	Decisions struct {
		Runtime struct {
			Decisions []struct {
				Pick     int
				Runnable []string
			}
			Forced uint64
		}
	}
	Error *struct {
		Kind    string
		Message string
		Failure *struct {
			Name    string
			Message string
		}
	}
}

func hostScript(ops ...string) string {
	var b strings.Builder
	for i, op := range ops {
		fmt.Fprintf(&b, "{\"v\":4,\"id\":%d,%s}\n", i+1, op)
	}
	return b.String()
}

func serveModel(t *testing.T, test host.Test, ops ...string) []replyFrame {
	t.Helper()
	var out bytes.Buffer
	if err := host.ServeOn(strings.NewReader(hostScript(ops...)), &out, test); err != nil {
		t.Fatalf("ServeOn: %v\n%s", err, out.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != len(ops) {
		t.Fatalf("got %d replies for %d ops: %s", len(lines), len(ops), out.String())
	}
	frames := make([]replyFrame, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &frames[i]); err != nil {
			t.Fatalf("decode reply %d: %v: %s", i, err, line)
		}
		if frames[i].V != 4 || frames[i].ID != i+1 || frames[i].OK == nil {
			t.Fatalf("bad reply envelope %d: %s", i, line)
		}
	}
	return frames
}

func TestModelIntegrationWithHostScheduler(t *testing.T) {
	setScript(t, "choose")
	const (
		describe = `"op":"describe"`
		open     = `"op":"open","seed":"42","nowNs":"1767225600000000001","nodes":["simulation"],"urls":{},"dataDir":"","bug":null,"restart":false`
		choices  = `"op":"choices","nowNs":"1767225600000000001","calls":[]`
		check    = `"op":"check","nowNs":"1767225600000000001","calls":[]`
		closeOp  = `"op":"close"`
	)
	act := `"op":"act","node":"simulation","nowNs":"1767225600000000001","action":"TestOne","schedules":{"runtime":{"replay":[{"at":0,"pick":2,"among":["task:0","task:1","task:2"],"nth":1}]}}`
	frames := serveModel(t, testConfig(t).Model(), describe, open, choices, act, check, closeOp)
	for i, frame := range frames {
		if !*frame.OK || frame.Error != nil {
			t.Fatalf("reply %d failed: %+v", i+1, frame)
		}
	}
	var described struct {
		Tests []struct {
			ID       string   `json:"id"`
			Hosts    []string `json:"hosts"`
			MaxSteps uint32   `json:"maxSteps"`
			Bug      string   `json:"bug"`
		}
	}
	if err := json.Unmarshal(frames[0].Result, &described); err != nil {
		t.Fatal(err)
	}
	if len(described.Tests) != 1 || described.Tests[0].ID != defaultTest ||
		!slices.Equal(described.Tests[0].Hosts, []string{"simulation"}) ||
		described.Tests[0].MaxSteps != 1 || described.Tests[0].Bug != "gosim" {
		t.Fatalf("description = %+v", described)
	}
	var choiceReply struct {
		Choices []struct {
			Weight int             `json:"weight"`
			Action json.RawMessage `json:"action"`
		}
	}
	if err := json.Unmarshal(frames[2].Result, &choiceReply); err != nil {
		t.Fatal(err)
	}
	if len(choiceReply.Choices) != 1 || choiceReply.Choices[0].Weight != 1 || string(choiceReply.Choices[0].Action) != `"TestOne"` {
		t.Fatalf("choices = %+v", choiceReply)
	}
	var actResult Result
	if err := json.Unmarshal(frames[3].Result, &actResult); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actResult.Choices, map[string]int{"task": 1}) || !slices.Equal(actResult.Emitted, []string{"2"}) {
		t.Fatalf("act result = %+v", actResult)
	}
	decisions := frames[3].Decisions.Runtime.Decisions
	if len(decisions) != 1 || decisions[0].Pick != 2 || !slices.Equal(decisions[0].Runnable, []string{"0", "1", "2"}) {
		t.Fatalf("runtime decisions = %+v", frames[3].Decisions.Runtime)
	}
	var events []struct {
		Node string          `json:"node"`
		Name string          `json:"name"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(frames[4].Events, &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Node != "simulation" || events[0].Name != "gosim" || string(events[0].Data) != `"2"` {
		t.Fatalf("check events = %s", frames[4].Events)
	}
}

func TestModelIntegrationSurfacesFailureOrigins(t *testing.T) {
	cases := []struct {
		script      string
		wantName    string
		wantMessage string
		wantEvents  int
	}{
		{"fail-assert", "gosim:sim_test.go:42", "stale update", 1},
		{"fail-panic", "gosim:panic: boom", "panic output", 0},
	}
	for _, tc := range cases {
		t.Run(tc.script, func(t *testing.T) {
			setScript(t, tc.script)
			const (
				open    = `"op":"open","seed":"42","nowNs":"1767225600000000001","nodes":["simulation"],"urls":{},"dataDir":"","bug":null,"restart":false`
				choices = `"op":"choices","nowNs":"1767225600000000001","calls":[]`
				check   = `"op":"check","nowNs":"1767225600000000001","calls":[]`
				closeOp = `"op":"close"`
			)
			act := `"op":"act","node":"simulation","nowNs":"1767225600000000001","action":"TestOne","schedules":{}`
			frames := serveModel(t, testConfig(t).Model(), open, choices, act, check, closeOp)
			if !*frames[0].OK || !*frames[1].OK || !*frames[2].OK {
				t.Fatalf("setup replies failed: %+v", frames[:3])
			}
			var actResult Result
			if err := json.Unmarshal(frames[2].Result, &actResult); err != nil {
				t.Fatal(err)
			}
			if actResult.Failure != tc.wantName || actResult.Message != tc.wantMessage {
				t.Fatalf("act result = %+v", actResult)
			}
			failureFrame := frames[3]
			if *failureFrame.OK || failureFrame.Error == nil || failureFrame.Error.Kind != "assert" ||
				failureFrame.Error.Message != tc.wantMessage || failureFrame.Error.Failure == nil ||
				failureFrame.Error.Failure.Name != tc.wantName || failureFrame.Error.Failure.Message != tc.wantMessage {
				t.Fatalf("failure reply = %+v error %+v", failureFrame, failureFrame.Error)
			}
			var events []json.RawMessage
			if err := json.Unmarshal(failureFrame.Events, &events); err != nil {
				t.Fatal(err)
			}
			if len(events) != tc.wantEvents {
				t.Fatalf("failure events = %s, want %d", failureFrame.Events, tc.wantEvents)
			}
			if !*frames[4].OK {
				t.Fatalf("close failed: %+v", frames[4])
			}
		})
	}
}
