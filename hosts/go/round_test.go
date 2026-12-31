package host_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	host "github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func scheduledAct(action, runtime string) string {
	return strings.TrimSuffix(act(action), `{}`) + `{"runtime":` + runtime + `}`
}

// Only the first act announces how many consecutive requests form the round.
func roundAct(size int, action string) string {
	return scheduledAct(action, fmt.Sprintf(`{"replay":[],"calls":%d}`, size))
}

func TestRoundGroupsByAppAndRestoresSendOrder(t *testing.T) {
	var calls []string
	test := echoTest(func(ctx *host.Context, trial *host.Trial) {
		var received []string
		trial.State = func() any { return received }
		trial.Act = host.Act(func(w *host.World, n int) error {
			calls = append(calls, fmt.Sprintf("act %d/%d", w.Step, n))
			w.Emit("request", n)
			if n == 2 {
				return w.Send("audit", n)
			}
			return w.Send("echo", n)
		})
		trial.Apps["echo"] = host.App{
			Handle: host.Handle(func(n int) (int, error) { return 0, errors.New("expected Round") }),
			Round: host.Round(func(ns []int) ([]int, error) {
				calls = append(calls, fmt.Sprintf("batch %v", ns))
				if ctx.Scheduler.ExpectedCalls() != 3 {
					return nil, errors.New("lost runtime.calls")
				}
				ctx.Scheduler.Pick([]schedule.Task{{ID: "a"}, {ID: "b"}})
				return []int{10, 30}, nil
			}),
		}
		trial.Apps["audit"] = host.App{Handle: host.Handle(func(n int) (int, error) {
			calls = append(calls, fmt.Sprintf("single %d", n))
			return 10 * n, nil
		})}
		trial.Reply = host.Reply(func(w *host.World, sent host.Sent, result int) error {
			received = append(received, fmt.Sprintf("%d %s %s=%d", sent.Step, sent.ID, sent.Action, result))
			return host.Assert(w.Step == 1 && len(w.Events) == 3, "shared-step", "lost events or step")
		})
	})
	test.Hosts, test.Concurrency = []string{"audit", "echo"}, 3
	r := runHost(t, test, open, choices, roundAct(3, `1`), act(`2`), act(`3`), reply, reply)
	r[0].success(t, "")
	r[1].success(t, `{"choices":[]}`)
	if !slices.Equal(calls, []string{"act 1/1", "act 1/2", "act 1/3", "batch [1 3]", "single 2"}) {
		t.Fatalf("round hooks: %v", calls)
	}
	for i, result := range []string{"10", "20", "30"} {
		r[2+i].success(t, result)
		wantJSON(t, r[2+i].State, `null`)
	}
	wantJSON(t, r[2].Events, `[
		{"node":"app","name":"request","tNs":"1767225600000000001","data":1},
		{"node":"app","name":"request","tNs":"1767225600000000001","data":2},
		{"node":"app","name":"request","tNs":"1767225600000000001","data":3}]`)
	wantJSON(t, r[2].Decisions.Runtime, `{"decisions":[{"pick":0,"runnable":["a","b"]}],"forced":0}`)
	for _, f := range r[3:] {
		wantJSON(t, f.Events, `[]`)
		wantJSON(t, f.Decisions.Runtime, noDecisions)
	}
	for _, f := range r[5:] {
		f.success(t, "")
		wantJSON(t, f.State, `["1 echo#1 1=10","1 audit#1 2=20","1 echo#2 3=30"]`)
	}
}

func TestRoundSerialFallbackAndConcurrencyLimit(t *testing.T) {
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		var sum int
		trial.Apps["echo"] = host.App{Handle: host.Handle(func(n int) (int, error) { sum += n; return sum, nil })}
	})
	test.Concurrency = 2
	r := runHost(t, test, open, roundAct(3, `100`), roundAct(2, `1`), act(`2`), act(`4`))
	r[0].success(t, "")
	r[1].failed(t, "protocol", "")
	r[2].success(t, `1`)
	r[3].success(t, `3`)
	r[4].success(t, `7`)
}

func TestRoundCommandsCannotMixWithSends(t *testing.T) {
	var sends int
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		trial.Apps["echo"] = host.App{Handle: func(json.RawMessage) (any, error) { sends++; return nil, nil }}
		trial.Act = host.Act(func(w *host.World, op string) error {
			switch op {
			case "advance":
				return w.Advance(time.Millisecond)
			case "end":
				return w.ReplyService(host.Call{ID: "svc#1", Service: "svc"}, host.EndStream())
			default:
				return w.Send("echo", op)
			}
		})
	})
	test.Concurrency, test.Services = 2, []string{"svc"}
	r := runHost(t, test, open, roundAct(2, `"send"`), act(`"advance"`), roundAct(2, `"end"`), act(`"send"`), roundAct(2, `"end"`), act(`"advance"`))
	r[0].success(t, "")
	for _, f := range r[1:5] {
		f.failed(t, "defect", "")
	}
	if sends != 0 {
		t.Fatalf("rejected rounds ran %d sends", sends)
	}
	r[5].success(t, `null`)
	r[6].success(t, `null`)
	wantJSON(t, r[5].Commands, `[{"serviceReply":{"service":"svc","call":"svc#1","part":{"kind":"end"}}},{"env":{"kind":"advance","by":{"ns":"1000000"}}}]`)
	wantJSON(t, r[6].Commands, "")
}

func TestRoundFailuresReachEveryRequest(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		round      func([]int) ([]int, error)
	}{
		{"too few results", "defect", func([]int) ([]int, error) { return []int{1}, nil }},
		{"panic", "defect", func([]int) ([]int, error) { panic("batch failed") }},
		{"assertion", "assert", func([]int) ([]int, error) { return nil, host.Assert(false, "sum", "bad sum") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test := echoTest(func(_ *host.Context, trial *host.Trial) {
				app := trial.Apps["echo"]
				app.Round = host.Round(tc.round)
				trial.Apps["echo"] = app
				trial.Reply = func(*host.World, host.Sent, json.RawMessage) error { return errors.New("failed sends reached Reply") }
			})
			test.Concurrency = 2
			r := runHost(t, test, open, roundAct(2, `1`), act(`2`), reply, closeTrial)
			r[0].success(t, "")
			for _, f := range r[1:3] {
				f.failed(t, tc.kind, "")
				if tc.kind == "assert" {
					wantJSON(t, f.Error.Failure, `{"name":"sum","message":"bad sum"}`)
				}
			}
			r[3].success(t, "")
			r[4].success(t, "")
		})
	}
}

func TestPartialRoundNeverRunsBufferedActs(t *testing.T) {
	for _, stop := range []string{"settle", "close", "EOF"} {
		t.Run(stop, func(t *testing.T) {
			var acts, closes int
			test := echoTest(func(_ *host.Context, trial *host.Trial) {
				trial.Act = func(*host.World, json.RawMessage) error { acts++; return nil }
				trial.Close = func() error { closes++; return nil }
			})
			test.Concurrency = 2
			ops := []string{open, roundAct(2, `1`)}
			if stop == "EOF" {
				var out bytes.Buffer
				err := host.ServeOn(strings.NewReader(script(ops...)), &out, test)
				if err == nil || !strings.Contains(err.Error(), "round") {
					t.Fatalf("partial round at EOF: %v", err)
				}
				readFrames(t, out.String(), 1)[0].success(t, "")
			} else {
				if stop == "close" {
					ops = append(ops, closeTrial)
				} else {
					ops = append(ops, settle)
				}
				ops = append(ops, settle)
				r := readFrames(t, transcript(t, script(ops...), test), 1, 3, 4)
				r[0].success(t, "")
				r[1].failed(t, "protocol", "round")
				if stop == "close" {
					r[2].failed(t, "not-open", "")
				} else {
					r[2].success(t, `null`)
				}
			}
			if acts != 0 || closes != 1 {
				t.Fatalf("partial round: %d acts, %d closes", acts, closes)
			}
		})
	}
}

func TestParallelOverlapsHandlersAndPreservesInputOrder(t *testing.T) {
	// No worker can finish until all three have entered. Release the last
	// input first; the timeout only bounds a broken serial implementation.
	var entered atomic.Int32
	ready := make(chan struct{})
	finished := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{}), ready}
	parallel := host.Parallel(func(n int) (int, error) {
		if entered.Add(1) == 3 {
			close(ready)
		}
		defer close(finished[n])
		select {
		case <-finished[n+1]:
			return 100 + n, nil
		case <-time.After(5 * time.Second):
			return 0, errors.New("handlers did not overlap")
		}
	})
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		app := trial.Apps["echo"]
		app.Round = parallel
		trial.Apps["echo"] = app
	})
	test.Concurrency = 3
	r := runHost(t, test, open, roundAct(3, `0`), act(`1`), act(`2`))
	r[0].success(t, "")
	r[1].success(t, `100`)
	r[2].success(t, `101`)
	r[3].success(t, `102`)
	if entered.Load() != 3 {
		t.Fatalf("entered %d handlers", entered.Load())
	}
}

func TestParallelConcurrentBatchesDoNotShareResults(t *testing.T) {
	parallel := host.Parallel(func(n int) (int, error) { return n * n, nil })
	for i := range 8 {
		t.Run(fmt.Sprintf("batch-%d", i), func(t *testing.T) {
			t.Parallel()
			input := []json.RawMessage{[]byte(fmt.Sprint(i)), []byte(fmt.Sprint(i + 1))}
			results, err := parallel(input)
			if err != nil || len(results) != 2 || results[0] != i*i || results[1] != (i+1)*(i+1) {
				t.Fatalf("batch %d: got %v, %v", i, results, err)
			}
		})
	}
}

func TestParallelJoinsWorkersOnErrorAndPanic(t *testing.T) {
	for _, fail := range []string{"error", "panic"} {
		t.Run(fail, func(t *testing.T) {
			failure := errors.New("worker rejected input")
			failed := make(chan struct{})
			var finished atomic.Int32
			parallel := host.Parallel(func(n int) (int, error) {
				defer finished.Add(1)
				if n == 0 {
					defer close(failed)
					if fail == "panic" {
						panic(failure)
					}
					return 0, failure
				}
				select {
				case <-failed:
					return n, nil
				case <-time.After(5 * time.Second):
					t.Error("failing worker never ran")
					return n, nil
				}
			})
			got, err := parallel([]json.RawMessage{[]byte(`0`), []byte(`1`), []byte(`2`)})
			if err == nil || !strings.Contains(err.Error(), failure.Error()) || got != nil || finished.Load() != 3 {
				t.Fatalf("Parallel: results %v, error %v, %d finished", got, err, finished.Load())
			}
		})
	}
}

func TestRoundDecodesWholeBatchBeforeStartingWork(t *testing.T) {
	var calls atomic.Int32
	for _, run := range []func([]json.RawMessage) ([]any, error){
		host.Round(func(ns []int) ([]int, error) { calls.Add(1); return ns, nil }),
		host.Parallel(func(n int) (int, error) { calls.Add(1); return n, nil }),
	} {
		if _, err := run([]json.RawMessage{[]byte(`1`), []byte(`"bad"`)}); err == nil || calls.Load() != 0 {
			t.Fatalf("bad second action: %v, %d calls", err, calls.Load())
		}
	}
}
