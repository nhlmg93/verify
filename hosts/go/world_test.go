package host_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	host "github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/gen"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func TestWorldNamedAppsSettleBeforeObservation(t *testing.T) {
	var hooks []string
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		for _, name := range []string{"left", "right"} {
			var value int
			trial.Apps[name] = host.App{
				Handle: host.Handle(func(n int) (int, error) {
					hooks = append(hooks, "handle "+name)
					value += n
					return value, nil
				}),
				Settle:  func() error { hooks = append(hooks, "settle "+name); return nil },
				Observe: func() any { hooks = append(hooks, "observe "+name); return value },
			}
		}
		delete(trial.Apps, "echo")
		trial.Choices = func(w *host.World) ([]host.Choice, error) { return []host.Choice{host.Exact(w.Snapshots)}, nil }
		trial.Act = host.Act(func(w *host.World, n int) error {
			w.Send("left", n)
			w.Send("right", n+1)
			w.Send("left", n+2)
			hooks = append(hooks, "act complete")
			return nil
		})
		trial.Reply = host.Reply(func(w *host.World, sent host.Sent, result int) error {
			hooks = append(hooks, fmt.Sprintf("reply %s %s %s=%d", sent.Host, sent.ID, sent.Action, result))
			return host.Equal("settled", map[string]int{"left": 6, "right": 3}, w.Snapshots)
		})
		trial.Check = func(w *host.World) error { hooks = append(hooks, fmt.Sprintf("check %d", w.Step)); return nil }
	})
	test.Hosts = []string{"right", "left"}
	r := runHost(t, test, open, choices, act(`2`), settle, reply, check, choices)
	r[0].success(t, "")
	r[1].success(t, `{"choices":[{"weight":1,"action":{"left":0,"right":0}}]}`)
	r[2].success(t, `null`)
	wantJSON(t, r[2].Commands, "")
	r[3].success(t, `{"left":6,"right":3}`)
	r[4].success(t, "")
	r[5].success(t, "")
	r[6].success(t, `{"choices":[{"weight":1,"action":{"left":6,"right":3}}]}`)
	want := []string{
		"settle right", "settle left", "observe right", "observe left", "check 0",
		"act complete", "handle left", "handle right", "handle left",
		"settle right", "settle left", "observe right", "observe left",
		"reply left left#1 2=2", "reply right right#1 3=3", "reply left left#2 4=6", "check 1",
	}
	if !slices.Equal(hooks, want) {
		t.Fatalf("hooks: %v, want %v", hooks, want)
	}
}

func TestWorldServiceCallsAndCommands(t *testing.T) {
	const calls = `[
		{"id":"api#1","service":"api","method":"POST","path":"/items?a=b","headers":{"x-id":"a","x-tag":["b","c"]},"body":{"id":18446744073709551615},"started":false},
		{"id":"api#2","service":"api","method":"GET","path":"/log","headers":{},"body":null,"started":true},
		{"id":"api#3","service":"api","method":"GET","path":"/slow","headers":{},"body":null,"started":true}]`
	const pending = `[{"id":"api#4","service":"api","method":"GET","path":"/next","headers":{},"body":null,"started":false}]`
	withCalls := func(op, body string) string { return strings.Replace(op, `[]`, strings.ReplaceAll(body, "\n", ""), 1) }
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		trial.Choices = func(w *host.World) ([]host.Choice, error) {
			c := w.Calls[0]
			if c.Service != "api" || c.Method != "POST" || c.Path != "/items?a=b" || c.Started || !w.Calls[1].Started || !slices.Equal(c.Headers["x-id"], []string{"a"}) || !slices.Equal(c.Headers["x-tag"], []string{"b", "c"}) {
				return nil, fmt.Errorf("wrong calls: %+v", w.Calls)
			}
			return []host.Choice{host.Exact(c.Body)}, nil
		}
		trial.Act = func(w *host.World, raw json.RawMessage) error {
			w.Send("echo", raw)
			w.ReplyService(w.Calls[0], host.Respond([]byte{0, 255, 1}))
			w.Advance(1500 * time.Microsecond)
			w.ReplyService(w.Calls[1], host.Stream([]byte{1, 2}))
			w.ReplyService(w.Calls[1], host.Stream(nil))
			w.ReplyService(w.Calls[1], host.EndStream())
			return w.ReplyService(w.Calls[2], host.CutStream())
		}
		trial.Reply = func(w *host.World, _ host.Sent, _ json.RawMessage) error { return w.Emit("pending", w.Calls[0].ID) }
		trial.Check = func(w *host.World) error { return host.Equal("remaining", 0, len(w.Calls)) }
	})
	test.Services = []string{"api"}
	r := runHost(t, test, open, withCalls(choices, calls), act(`{"id":18446744073709551615}`), withCalls(reply, pending), check)
	r[0].success(t, "")
	r[1].success(t, `{"choices":[{"action":{"id":18446744073709551615},"weight":1}]}`)
	r[2].success(t, `{"id":18446744073709551615}`)
	wantJSON(t, r[2].Commands, `[
		{"serviceReply":{"service":"api","call":"api#1","part":{"kind":"respond","bytes":"AP8B"}}},
		{"env":{"kind":"advance","by":{"ns":"1500000"}}},
		{"serviceReply":{"service":"api","call":"api#2","part":{"kind":"send","bytes":"AQI="}}},
		{"serviceReply":{"service":"api","call":"api#2","part":{"kind":"send","bytes":""}}},
		{"serviceReply":{"service":"api","call":"api#2","part":{"kind":"end"}}},
		{"serviceReply":{"service":"api","call":"api#3","part":{"kind":"cut"}}}]`)
	r[3].success(t, "")
	wantJSON(t, r[3].Commands, "")
	wantJSON(t, r[3].Events, `[{"node":"app","name":"pending","tNs":"1767225600000000001","data":"api#4"}]`)
	r[4].success(t, "")
}

func TestWorldRejectsInvalidCommandsBeforeExecution(t *testing.T) {
	var executed int
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		trial.Apps["echo"] = host.App{Handle: func(json.RawMessage) (any, error) { executed++; return nil, nil }}
		trial.Act = host.Act(func(w *host.World, op string) error {
			// Ignoring a command error must not turn an invalid act into success.
			w.Send("echo", 1)
			switch op {
			case "service first":
				w.ReplyService(host.Call{ID: "api#1", Service: "api"}, host.EndStream())
				w.Send("echo", 2)
			case "advance first":
				w.Advance(0)
				w.Send("echo", 2)
			case "bad service":
				w.ReplyService(host.Call{ID: "other#1", Service: "other"}, host.EndStream())
			case "negative":
				w.Advance(-1)
			case "bad host":
				w.Send("absent", 3)
			case "bad payload":
				w.Send("echo", math.NaN())
			case "bad event":
				w.Emit("bad", make(chan int))
			}
			return nil
		})
	})
	test.Services = []string{"api"}
	r := runHost(t, test, open, act(`"service first"`), act(`"advance first"`), act(`"bad service"`), act(`"negative"`), act(`"bad payload"`), act(`"bad event"`), act(`"bad host"`))
	r[0].success(t, "")
	for _, f := range r[1:7] {
		f.failed(t, "defect", "")
	}
	r[7].failed(t, "assert", "absent")
	if executed != 0 {
		t.Fatalf("invalid acts executed %d queued sends", executed)
	}
}

func TestWorldReadOnlyHooks(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		misuse     func(*host.World)
	}{
		{"Send", "defect", func(w *host.World) { w.Send("echo", 1) }},
		{"Advance", "defect", func(w *host.World) { w.Advance(1) }},
		{"ReplyService", "defect", func(w *host.World) { w.ReplyService(host.Call{ID: "api#1", Service: "api"}, host.EndStream()) }},
		{"forced pick", "settle-did-work", func(w *host.World) { w.Scheduler.Pick([]schedule.Task{{ID: "one"}}) }},
		{"decision", "settle-did-work", func(w *host.World) { w.Scheduler.Pick([]schedule.Task{{ID: "one"}, {ID: "two"}}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test := echoTest(func(_ *host.Context, trial *host.Trial) {
				trial.Choices = func(w *host.World) ([]host.Choice, error) { tc.misuse(w); return nil, nil }
				trial.Check = func(w *host.World) error {
					if w.Step > 0 {
						tc.misuse(w)
					}
					return nil
				}
			})
			test.Services = []string{"api"}
			r := runHost(t, test, open, choices, act(`1`), check)
			r[0].success(t, "")
			r[1].failed(t, tc.kind, "")
			r[2].success(t, `1`)
			r[3].failed(t, tc.kind, "")
		})
	}
}

func TestWorldCollectLabels(t *testing.T) {
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		trial.Check = func(w *host.World) error {
			if w.Step > 0 {
				return w.Collect("after-step")
			}
			w.Collect("boot")
			w.Collect("boot", "events")
			return w.Collect("boot", "phase")
		}
		trial.Choices = func(w *host.World) ([]host.Choice, error) { w.Collect("choice"); return nil, nil }
		trial.Act = host.Act(func(w *host.World, n int) error {
			if n == 0 {
				w.Collect("act")
			}
			return w.Send("echo", n)
		})
		trial.Reply = host.Reply(func(w *host.World, _ host.Sent, n int) error { return w.Collect("reply") })
	})
	r := runHost(t, test, open, choices, act(`0`), act(`1`), reply, check, check)
	r[0].success(t, "")
	wantJSON(t, r[0].Labels, `[{"tag":"boot"},{"tag":"boot","category":"phase"}]`)
	r[1].failed(t, "defect", "")
	r[2].failed(t, "defect", "")
	r[3].success(t, `1`)
	wantJSON(t, r[3].Labels, "")
	r[4].failed(t, "defect", "")
	for _, f := range r[5:] {
		f.success(t, "")
		wantJSON(t, f.Labels, `[{"tag":"after-step"}]`)
	}
}

func TestWorldCollectRejectsInvalidLabels(t *testing.T) {
	// Like Swift and Rust, invalid user labels are callback defects, not
	// protocol failures discovered after a successful open has gone live.
	for name, collect := range map[string]func(*host.World){
		"empty tag":      func(w *host.World) { w.Collect("") },
		"empty category": func(w *host.World) { w.Collect("x", "") },
		"long tag":       func(w *host.World) { w.Collect(strings.Repeat("é", 513)) },
		"long category":  func(w *host.World) { w.Collect("x", strings.Repeat("é", 129)) },
		"too many": func(w *host.World) {
			for i := range 65 {
				w.Collect(fmt.Sprint(i))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			test := echoTest(func(_ *host.Context, trial *host.Trial) {
				trial.Check = func(w *host.World) error { collect(w); return nil }
			})
			r := runHost(t, test, open, settle)
			if r[1].Error == nil {
				t.Error("invalid boot labels left the trial active")
			}
			r[0].failed(t, "defect", "")
			r[1].failed(t, "not-open", "")
		})
	}
}

func TestWorldClockTimersFollowRunnerTime(t *testing.T) {
	test := echoTest(func(ctx *host.Context, trial *host.Trial) {
		var fired []uint64
		ctx.Clock.AfterFunc(5*time.Nanosecond, func() { fired = append(fired, ctx.Clock.NowNS()) })
		app := trial.Apps["echo"]
		app.NextTimerNS = func() *uint64 {
			deadline := uint64(1767225600000000009)
			if ctx.Clock.NowNS() >= deadline {
				return nil
			}
			return &deadline
		}
		app.Observe = func() any { return ctx.Clock.NowNS() }
		trial.Apps["echo"] = app
		trial.State = func() any { return fired }
		trial.Act = func(w *host.World, _ json.RawMessage) error {
			w.Advance(8 * time.Nanosecond)
			return w.Emit("advance requested", w.Clock.NowNS())
		}
	})
	r := runHost(t, test, open, act(`null`), strings.Replace(turn, `0001"`, `0007"`, 1),
		strings.Replace(settle, `0001"`, `0009"`, 1), settle)
	r[0].success(t, "")
	r[1].success(t, `null`)
	for _, f := range r[:2] {
		wantJSON(t, f.NextTimerNS, `"1767225600000000006"`)
		wantJSON(t, f.Timers, `{"app":"1767225600000000006"}`)
		wantJSON(t, f.State, `null`)
	}
	wantJSON(t, r[1].Commands, `[{"env":{"kind":"advance","by":{"ns":"8"}}}]`)
	wantJSON(t, r[1].Events, `[{"node":"app","name":"advance requested","tNs":"1767225600000000001","data":1767225600000000001}]`)
	r[2].success(t, "")
	wantJSON(t, r[2].NextTimerNS, `"1767225600000000009"`)
	wantJSON(t, r[2].Timers, `{"app":"1767225600000000009"}`)
	wantJSON(t, r[2].State, `[1767225600000000006]`)
	for _, f := range r[3:] {
		f.success(t, `1767225600000000009`) // even an older request cannot rewind the clock
		wantJSON(t, f.NextTimerNS, `null`)
		wantJSON(t, f.Timers, `{"app":null}`)
		wantJSON(t, f.State, `[1767225600000000006]`)
	}
}

func TestWorldSchedulerReplayContinuesOnTurnAndResetsOnAct(t *testing.T) {
	test := echoTest(func(ctx *host.Context, trial *host.Trial) {
		var pending bool
		trial.Apps["echo"] = host.App{
			Handle: func(json.RawMessage) (any, error) {
				pending = true
				ctx.Scheduler.Pick([]schedule.Task{{ID: "forced"}})
				tasks := []schedule.Task{{ID: "2", Label: "refund"}, {ID: "1", Label: "charge"}}
				return tasks[ctx.Scheduler.Pick(tasks)].Label, nil
			},
			Settle: func() error {
				if pending {
					pending = false
					ctx.Scheduler.Pick([]schedule.Task{{ID: "1"}, {ID: "3"}})
				}
				return nil
			},
		}
	})
	r := runHost(t, test, open, scheduledAct(`1`, `{"replay":[{"at":0,"pick":1}]}`), turn, settle, reply, check, act(`2`))
	r[0].success(t, "")
	r[1].success(t, `"refund"`)
	wantJSON(t, r[1].Decisions.Runtime, `{"decisions":[{"runnable":["1","2"],"pick":1}],"labels":{"1":"charge","2":"refund"},"forced":1}`)
	r[2].success(t, "")
	wantJSON(t, r[2].Decisions.Runtime, `{"decisions":[{"runnable":["3","1"],"pick":0}],"forced":0}`)
	r[3].success(t, `null`)
	r[4].success(t, "")
	r[5].success(t, "")
	for _, f := range r[3:6] {
		wantJSON(t, f.Decisions.Runtime, noDecisions)
	}
	r[6].success(t, `"charge"`)
	wantJSON(t, r[6].Decisions.Runtime, `{"decisions":[{"runnable":["1","2"],"pick":0}],"labels":{"1":"charge","2":"refund"},"forced":1}`)
}

func TestWorldInvalidChoices(t *testing.T) {
	for name, choice := range map[string]host.Choice{"zero weight": host.Exact(1).Weight(0), "no name": host.Generated("", gen.Bool())} {
		t.Run(name, func(t *testing.T) {
			test := echoTest(func(_ *host.Context, trial *host.Trial) {
				trial.Choices = func(*host.World) ([]host.Choice, error) { return []host.Choice{choice}, nil }
			})
			r := runHost(t, test, open, choices)
			r[0].success(t, "")
			r[1].failed(t, "defect", "")
		})
	}
}

func TestTypedCallbackErrors(t *testing.T) {
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		var busy bool
		trial.Act = host.Act(func(w *host.World, n int) error { return w.Send("echo", n) })
		trial.Apps["echo"] = host.App{
			Handle: host.Handle(func(n uint8) (string, error) {
				if n == 1 {
					panic("handler crashed")
				}
				busy = true
				return "wrong type", nil
			}),
			Settle: func() error {
				if busy {
					return errors.New("still busy")
				}
				return nil
			},
		}
		trial.Reply = host.Reply(func(*host.World, host.Sent, int) error { return errors.New("unexpected typed callback") })
	})
	r := runHost(t, test, open, act(`"bad"`), act(`-1`), act(`1`), act(`2`), reply, turn, closeTrial)
	r[0].success(t, "")
	r[1].failed(t, "defect", "decode")
	r[2].failed(t, "defect", "decode")
	r[3].failed(t, "defect", "handler crashed")
	if r[3].Error.Stack == "" {
		t.Fatal("panic omitted stack")
	}
	r[4].success(t, `"wrong type"`)
	r[5].failed(t, "defect", "decode")
	r[6].failed(t, "no-quiet", "still busy")
	r[7].success(t, "")
}

func TestEqualComparesJSONObjectsWithoutRoundingIntegers(t *testing.T) {
	test := echoTest(func(_ *host.Context, trial *host.Trial) {
		trial.Reply = func(_ *host.World, _ host.Sent, got json.RawMessage) error {
			return host.Equal("object", map[string]uint64{"a": 1, "b": math.MaxUint64}, got)
		}
	})
	r := runHost(t, test, open, act(`{"b":18446744073709551615,"a":1}`), reply, act(`{"a":1,"b":18446744073709551614}`), reply)
	r[0].success(t, "")
	r[1].success(t, `{"a":1,"b":18446744073709551615}`)
	t.Run("object order", func(t *testing.T) { r[2].success(t, "") })
	r[3].success(t, `{"a":1,"b":18446744073709551614}`)
	r[4].failed(t, "assert", "")
	wantJSON(t, r[4].Error.Failure, fmt.Sprintf(`{"name":"object","message":%q,"expected":{"a":1,"b":18446744073709551615},"observed":{"a":1,"b":18446744073709551614}}`, r[4].Error.Message))
}
