package host_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	host "github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/gen"
)

// Use the runner's JSON lines, not the SDK's request or reply codecs. The node
// on the wire is "app" even when the local test composes several named apps.
const (
	describe    = `"op":"describe"`
	open        = `"op":"open","seed":"18446744073709551615","nowNs":"1767225600000000001","nodes":["app"],"urls":{},"dataDir":"","bug":null,"restart":false`
	choices     = `"op":"choices","nowNs":"1767225600000000001","calls":[]`
	turn        = `"op":"turn","node":"app","nowNs":"1767225600000000001","timers":true,"schedules":{}`
	settle      = `"op":"settle","node":"app","nowNs":"1767225600000000001"`
	reply       = `"op":"reply","node":"app","nowNs":"1767225600000000001","calls":[]`
	check       = `"op":"check","nowNs":"1767225600000000001","calls":[]`
	closeTrial  = `"op":"close"`
	noDecisions = `{"decisions":[],"forced":0}`
)

func act(action string) string {
	return `"op":"act","node":"app","nowNs":"1767225600000000001","action":` + action + `,"schedules":{}`
}

func script(ops ...string) string {
	var b strings.Builder
	for i, op := range ops {
		fmt.Fprintf(&b, "{\"v\":4,\"id\":%d,%s}\n", i+1, op)
	}
	return b.String()
}

type frame struct {
	V, ID                                   int
	OK                                      json.RawMessage
	Idle                                    bool
	Result, State, Commands, Labels, Events json.RawMessage
	NextTimerNS, Timers, Out, Done, Nodes   json.RawMessage
	Decisions                               struct{ Platform, Runtime, DB json.RawMessage }
	Error                                   *struct {
		Kind, Message, Stack string
		Failure              json.RawMessage
	}
}

// An empty expectation means absent, distinct from explicit JSON null. Preserve
// integers beyond 2^53 while comparing objects independently of key order.
func wantJSON(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	if string(got) == want {
		return
	}
	decode := func(raw string) any {
		t.Helper()
		var value any
		d := json.NewDecoder(strings.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(&value); err != nil {
			t.Fatalf("invalid JSON %q: %v", raw, err)
		}
		return value
	}
	if want == "" || got == nil || !reflect.DeepEqual(decode(string(got)), decode(want)) {
		t.Fatalf("got JSON %s, want %s (empty means absent)", got, want)
	}
}

func (r frame) success(t *testing.T, result string) {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("reply %d: unexpected %s: %s", r.ID, r.Error.Kind, r.Error.Message)
	}
	wantJSON(t, r.OK, "true")
	wantJSON(t, r.Result, result)
}

func (r frame) failed(t *testing.T, kind, message string) {
	t.Helper()
	wantJSON(t, r.OK, "false")
	if r.Error == nil || r.Error.Kind != kind || r.Error.Message == "" || !strings.Contains(r.Error.Message, message) {
		t.Fatalf("reply %d: got %+v, want %s containing %q", r.ID, r.Error, kind, message)
	}
	if (r.Error.Failure != nil) != (kind == "assert") {
		t.Fatalf("reply %d: wrong failure payload: %+v", r.ID, r.Error)
	}
	wantJSON(t, r.Result, "")
	wantJSON(t, r.Commands, "")
	wantJSON(t, r.Labels, "")
}

func readFrames(t *testing.T, data string, ids ...int) []frame {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	if !strings.HasSuffix(data, "\n") || len(lines) != len(ids) {
		t.Fatalf("want reply lines for %v, got %q", ids, data)
	}
	frames := make([]frame, len(ids))
	for i, id := range ids {
		r := &frames[i]
		decoder := json.NewDecoder(strings.NewReader(lines[i]))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(r); err != nil || !json.Valid([]byte(lines[i])) {
			t.Fatalf("decode reply %d: %v: %s", id, err, lines[i])
		}
		if r.V != 4 || r.ID != id || !r.Idle || r.NextTimerNS == nil || r.Decisions.Runtime == nil ||
			len(r.Timers) == 0 || r.Timers[0] != '{' || len(r.Events) == 0 || r.Events[0] != '[' {
			t.Fatalf("bad v4 envelope for request %d: %s", id, lines[i])
		}
		wantJSON(t, r.Out, `[]`)
		wantJSON(t, r.Done, `[]`)
		wantJSON(t, r.Nodes, `[]`)
		wantJSON(t, r.Decisions.Platform, noDecisions)
		wantJSON(t, r.Decisions.DB, "")
	}
	return frames
}

func transcript(t *testing.T, input string, tests ...host.Test) string {
	t.Helper()
	var out bytes.Buffer
	if err := host.ServeOn(strings.NewReader(input), &out, tests...); err != nil {
		t.Fatalf("ServeOn: %v\n%s", err, out.String())
	}
	return out.String()
}

func runHost(t *testing.T, test host.Test, ops ...string) []frame {
	t.Helper()
	ids := make([]int, len(ops))
	for i := range ids {
		ids[i] = i + 1
	}
	return readFrames(t, transcript(t, script(ops...), test), ids...)
}

// A fresh state-free echo app for tests that override only the hooks at issue.
func echoTest(configure func(*host.Context, *host.Trial)) host.Test {
	return host.Test{ID: "echo", Hosts: []string{"echo"}, Open: func(ctx *host.Context) (*host.Trial, error) {
		trial := &host.Trial{
			Apps:    map[string]host.App{"echo": {Handle: func(raw json.RawMessage) (any, error) { return raw, nil }}},
			Choices: func(*host.World) ([]host.Choice, error) { return nil, nil },
			Act:     func(w *host.World, raw json.RawMessage) error { return w.Send("echo", raw) },
		}
		if configure != nil {
			configure(ctx, trial)
		}
		return trial, nil
	}}
}

func counterTest() host.Test {
	type total struct {
		Total int `json:"total"`
	}
	return host.Test{
		ID: "counter", Hosts: []string{"counter"}, Bug: "lost-add", MaxSteps: 12, Description: "adds",
		Open: func(ctx *host.Context) (*host.Trial, error) {
			var app, promised, acknowledged int
			return &host.Trial{
				Apps: map[string]host.App{"counter": {
					Handle: host.Handle(func(n int) (total, error) {
						app += n
						if ctx.Bug == "lost-add" {
							app--
						}
						return total{app}, nil
					}),
					Observe: func() any { return total{app} },
				}},
				State: func() any { return map[string]int{"promised": promised, "ack": acknowledged} },
				Choices: func(w *host.World) ([]host.Choice, error) {
					if w.Step > 1 {
						return nil, nil
					}
					return []host.Choice{host.Exact(2), host.Generated("add", gen.Int(1, 3)).Weight(3)}, w.Emit("choices", w.Step)
				},
				Act: host.Act(func(w *host.World, n int) error {
					promised += n
					w.Emit("act", w.Step)
					return w.Send("counter", n)
				}),
				Reply: host.Reply(func(w *host.World, sent host.Sent, got total) error {
					acknowledged = got.Total
					w.Emit("reply", sent.ID)
					return host.Equal("total-agrees", total{promised}, got)
				}),
				Check: func(w *host.World) error {
					snap, err := host.Decode[total](w.Snapshots["counter"])
					if err != nil {
						return err
					}
					w.Emit("check", w.Step)
					return host.Equal("at-quiet", acknowledged, snap.Total)
				},
			}, nil
		},
	}
}

func TestServeOnLifecycle(t *testing.T) {
	input := script(describe, choices, open, choices, act(`2`), turn, settle, reply, reply, check,
		act(`3`), settle, reply, check, choices, closeTrial, settle)
	data := transcript(t, input, counterTest())
	if data != transcript(t, input, counterTest()) {
		t.Fatal("same script did not replay byte for byte")
	}
	r := readFrames(t, data, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17)
	r[0].success(t, `{"tests":[{"id":"counter","hosts":["counter"],"description":"adds","bug":"lost-add","maxSteps":12}]}`)
	r[1].failed(t, "not-open", "")
	r[2].success(t, "")
	wantJSON(t, r[2].State, `{"promised":0,"ack":0}`)
	wantJSON(t, r[2].Timers, `{"app":null}`)
	wantJSON(t, r[2].Events, `[{"node":"app","name":"check","tNs":"1767225600000000001","data":0}]`)
	r[3].success(t, `{"choices":[{"weight":1,"action":2},{"weight":3,"name":"add","gen":{"kind":"int","min":1,"max":3}}]}`)
	wantJSON(t, r[3].Events, `[{"node":"app","name":"choices","tNs":"1767225600000000001","data":1}]`)
	r[4].success(t, `{"total":2}`)
	wantJSON(t, r[4].State, `{"promised":2,"ack":0}`)
	wantJSON(t, r[4].Events, `[{"node":"app","name":"act","tNs":"1767225600000000001","data":1}]`)
	r[5].success(t, "")
	r[6].success(t, `{"total":2}`)
	wantJSON(t, r[6].State, `{"promised":2,"ack":0}`)
	r[7].success(t, "")
	wantJSON(t, r[7].Events, `[{"node":"app","name":"reply","tNs":"1767225600000000001","data":"counter#1"}]`)
	wantJSON(t, r[7].State, `{"promised":2,"ack":2}`)
	r[8].success(t, "")
	wantJSON(t, r[8].Events, `[]`)
	r[9].success(t, "")
	wantJSON(t, r[9].Events, `[{"node":"app","name":"check","tNs":"1767225600000000001","data":1}]`)
	r[10].success(t, `{"total":5}`) // act without choices starts a new step
	wantJSON(t, r[10].Events, `[{"node":"app","name":"act","tNs":"1767225600000000001","data":2}]`)
	r[11].success(t, `{"total":5}`)
	r[12].success(t, "")
	wantJSON(t, r[12].Events, `[{"node":"app","name":"reply","tNs":"1767225600000000001","data":"counter#2"}]`)
	r[13].success(t, "")
	wantJSON(t, r[13].State, `{"promised":5,"ack":5}`)
	r[14].success(t, `{"choices":[]}`)
	r[15].success(t, "")
	r[16].failed(t, "not-open", "")
	for _, f := range r {
		wantJSON(t, f.Commands, "")
		wantJSON(t, f.Labels, "")
		wantJSON(t, f.Decisions.Runtime, noDecisions)
	}
}

func TestServeOnPlantedBugAndFixedTrial(t *testing.T) {
	bug := strings.Replace(open, `"bug":null`, `"bug":"lost-add"`, 1)
	r := runHost(t, counterTest(), bug, act(`3`), settle, reply, closeTrial, open, act(`3`), settle, reply, check)
	r[0].success(t, "")
	r[1].success(t, `{"total":2}`)
	r[2].success(t, `{"total":2}`)
	r[3].failed(t, "assert", "sent in step 1")
	if !strings.Contains(r[3].Error.Message, "counter#1") {
		t.Fatalf("missing send: %s", r[3].Error.Message)
	}
	wantJSON(t, r[3].Error.Failure, fmt.Sprintf(`{"name":"total-agrees","message":%q,"expected":{"total":3},"observed":{"total":2}}`, r[3].Error.Message))
	wantJSON(t, r[3].State, `{"promised":3,"ack":2}`)
	r[4].success(t, "")
	r[5].success(t, "")
	wantJSON(t, r[5].State, `{"promised":0,"ack":0}`)
	r[6].success(t, `{"total":3}`)
	r[7].success(t, `{"total":3}`)
	r[8].success(t, "")
	wantJSON(t, r[8].Events, `[{"node":"app","name":"reply","tNs":"1767225600000000001","data":"counter#1"}]`)
	r[9].success(t, "")
}

func TestServeOnAssertionAndKnownBug(t *testing.T) {
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		trial.Check = func(w *host.World) error {
			w.Collect("checked")
			return host.Assert(w.Step == 0, "drift", "changed after boot")
		}
		trial.Act = host.Act(func(w *host.World, n int) error {
			if n < 0 {
				return fmt.Errorf("withdraw: %w", host.KnownBug("underflow", "issue-42"))
			}
			return nil
		})
	})
	r := runHost(t, test, open, act(`1`), check, closeTrial, open, act(`-1`))
	r[0].success(t, "")
	r[1].success(t, `null`)
	r[2].failed(t, "assert", "changed after boot")
	wantJSON(t, r[2].Error.Failure, `{"name":"drift","message":"changed after boot"}`)
	r[3].success(t, "")
	r[4].success(t, "")
	r[5].failed(t, "assert", "underflow")
	wantJSON(t, r[5].Error.Failure, `{"name":"underflow","knownBug":true,"issue":"issue-42","message":"withdraw: known bug: underflow"}`)
	for _, f := range r {
		wantJSON(t, f.State, "")
	}
}

func TestServeOnTestSelectionAndContext(t *testing.T) {
	var opened int
	test := echoTest(func(ctx *host.Context, trial *host.Trial) {
		opened++
		if ctx.Seed != math.MaxUint64 || ctx.Bug != "stale" || ctx.Clock.NowNS() != 1767225600000000001 || ctx.URLs["db"] != "http://db.test" || !ctx.Restart || ctx.DataDir != "data" || ctx.SharedDir != "shared" || ctx.RecordDir != "record" {
			t.Errorf("wrong open context: %+v", ctx)
		}
	})
	test.Services = []string{"db"}
	test.Concurrency, test.Processes, test.AllowPending = 3, 2, true
	test.Cover = []host.Coverage{{Label: "boot", MinPercent: 12.5}}
	selected := `"op":"open","test":"echo","seed":"18446744073709551615","nowNs":"1767225600000000001","nodes":["app"],"urls":{"db":"http://db.test"},"bug":"stale","restart":true,"dataDir":"data","sharedDir":"shared","recordDir":"record"`
	input := script(describe, open, open+`,"test":"missing"`, selected, selected, act(`18446744073709551615`), settle, closeTrial)
	r := readFrames(t, transcript(t, input, counterTest(), test), 1, 2, 3, 4, 5, 6, 7, 8)
	r[0].success(t, `{"tests":[{"id":"counter","hosts":["counter"],"description":"adds","bug":"lost-add","maxSteps":12},{"id":"echo","hosts":["echo"],"services":["db"],"concurrency":3,"processes":2,"allowPending":true,"cover":[{"label":"boot","minPercent":12.5}]}]}`)
	r[1].failed(t, "protocol", "")
	r[2].failed(t, "protocol", "missing")
	r[3].success(t, "")
	r[4].failed(t, "protocol", "open")
	r[5].success(t, `18446744073709551615`)
	r[6].success(t, `null`)
	r[7].success(t, "")
	if opened != 1 {
		t.Fatalf("opened %d times", opened)
	}
}

func TestServeOnRejectsInvalidRegistration(t *testing.T) {
	valid := echoTest(nil)
	for name, tests := range map[string][]host.Test{
		"none":              nil,
		"duplicate":         {valid, valid},
		"no ID":             {{Hosts: valid.Hosts, Open: valid.Open}},
		"no apps":           {{ID: "x", Open: valid.Open}},
		"no Open":           {{ID: "x", Hosts: valid.Hosts}},
		"empty name":        {{ID: "x", Hosts: []string{""}, Open: valid.Open}},
		"duplicate app":     {{ID: "x", Hosts: []string{"a", "a"}, Open: valid.Open}},
		"duplicate service": {{ID: "x", Hosts: valid.Hosts, Services: []string{"db", "db"}, Open: valid.Open}},
		"concurrency":       {{ID: "x", Hosts: valid.Hosts, Concurrency: 1, Open: valid.Open}},
		"duplicate label":   {{ID: "x", Hosts: valid.Hosts, Cover: []host.Coverage{{Label: "a"}, {Label: "a"}}, Open: valid.Open}},
		"percent":           {{ID: "x", Hosts: valid.Hosts, Cover: []host.Coverage{{Label: "a", MinPercent: 101}}, Open: valid.Open}},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := host.ServeOn(strings.NewReader(script(describe)), &out, tests...); err == nil || out.Len() != 0 {
				t.Fatalf("got error %v, output %q", err, out.String())
			}
		})
	}
}

func TestServeOnInvalidTrialDoesNotStayOpen(t *testing.T) {
	for name, configure := range map[string]func(*host.Trial){
		"missing choices": func(trial *host.Trial) { trial.Choices = nil },
		"missing app":     func(trial *host.Trial) { delete(trial.Apps, "echo") },
		"missing handle":  func(trial *host.Trial) { trial.Apps["echo"] = host.App{} },
		"bad snapshot": func(trial *host.Trial) {
			app := trial.Apps["echo"]
			app.Observe = func() any { return math.Inf(1) }
			trial.Apps["echo"] = app
		},
		"state panic": func(trial *host.Trial) { trial.State = func() any { panic("state unavailable") } },
	} {
		t.Run(name, func(t *testing.T) {
			var closes int
			test := echoTest(func(_ *host.Context, trial *host.Trial) {
				configure(trial)
				trial.Close = func() error { closes++; return nil }
			})
			r := runHost(t, test, open, choices)
			r[0].failed(t, "defect", "")
			r[1].failed(t, "not-open", "")
			if closes != 1 {
				t.Fatalf("invalid trial closed %d times", closes)
			}
		})
	}
}

func TestServeOnInvalidRequests(t *testing.T) {
	r := runHost(t, echoTest(nil), strings.Replace(open, `["app"]`, `["a","b"]`, 1), open,
		strings.Replace(settle, `"app"`, `"other"`, 1), `"op":"unknown"`, act(`{"x":1,"x":2}`),
		`"op":"act","node":"app","nowNs":123,"action":1,"schedules":{}`,
		`"op":"evict","node":"app","nowNs":"1"`, `"op":"turn","node":"app","nowNs":"1","deliver":{},"schedules":{}`,
		act(`"still open"`), closeTrial)
	r[0].failed(t, "unknown-node", "")
	r[1].success(t, "")
	r[2].failed(t, "unknown-node", "other")
	for _, f := range r[3:8] {
		f.failed(t, "protocol", "")
	}
	r[8].success(t, `"still open"`)
	r[9].success(t, "")
}

func TestServeOnCleanupAfterFailedOpenCloseAndEOF(t *testing.T) {
	var closed []string
	var attempts int
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		attempts++
		for _, name := range []string{"echo", "other"} {
			app := trial.Apps["echo"]
			app.Close = func() error {
				closed = append(closed, name)
				if attempts == 2 && name == "other" {
					panic("close failed")
				}
				return nil
			}
			trial.Apps[name] = app
		}
		trial.Close = func() error { closed = append(closed, "trial"); return nil }
		trial.Check = func(*host.World) error { return host.Assert(attempts > 1, "boot", "bad initial state") }
	})
	test.Hosts = []string{"echo", "other"}
	r := runHost(t, test, open, settle, open, closeTrial, open)
	r[0].failed(t, "assert", "bad initial state")
	r[1].failed(t, "not-open", "")
	r[2].success(t, "")
	r[3].failed(t, "defect", "close failed")
	r[4].success(t, "")
	if !slices.Equal(closed, slices.Repeat([]string{"other", "echo", "trial"}, 3)) {
		t.Fatalf("cleanup order: %v", closed)
	}
}

func TestServeOnStreamErrorsCloseTrial(t *testing.T) {
	cleanupErr := errors.New("trial cleanup failed")
	test := echoTest(func(_ *host.Context, trial *host.Trial) { trial.Close = func() error { return cleanupErr } })
	for _, bad := range []string{"not JSON\n", `{"v":4,"op":"act"}` + "\n"} {
		var out bytes.Buffer
		err := host.ServeOn(strings.NewReader(script(open)+bad), &out, test)
		if !errors.Is(err, cleanupErr) || err.Error() == cleanupErr.Error() {
			t.Fatalf("lost input or cleanup error: %v", err)
		}
		readFrames(t, out.String(), 1)[0].success(t, "")
	}
	reader, writer := io.Pipe()
	reader.Close()
	defer writer.Close()
	err := host.ServeOn(strings.NewReader(script(open)), writer, test)
	if !errors.Is(err, io.ErrClosedPipe) || !errors.Is(err, cleanupErr) {
		t.Fatalf("lost write or cleanup error: %v", err)
	}
}
