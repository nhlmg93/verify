package wire_test

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/internal/wire"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

// Host requests from crates/tear-protocol/tests/{v4,wire}.rs and Swift's
// ProtocolTests.swift. Framing (including the newline) belongs to channel.
const (
	openFrame = `{"v":4,"id":1,"op":"open","test":"ledger","seed":"18446744073709551615","nowNs":"1767225600000000000","nodes":["app"],"urls":{"api":"http://127.0.0.1:9000"},"dataDir":"/t/app","sharedDir":"/t/shared","recordDir":"/rec/app","bug":"withdraw","restart":false}`
	callFrame = `{"id":"llm#1","service":"llm","method":"POST","path":"/v1/chat","headers":{"content-type":"application/json","x-tags":["a","b"]},"body":{"text":"hi"},"started":true}`
	actFrame  = `{"v":4,"id":3,"op":"act","node":"app","nowNs":"5","action":null,"schedules":{"db":{"strategy":"pct","seed":"9","points":8}}}`
)

func TestDecodeHostV4(t *testing.T) {
	call := wire.Call{ID: "llm#1", Service: "llm", Method: "POST", Path: "/v1/chat",
		Headers: map[string][]string{"content-type": {"application/json"}, "x-tags": {"a", "b"}},
		Body:    json.RawMessage(`{"text":"hi"}`), Started: true}
	for _, tc := range []struct {
		frame string
		want  wire.Request
	}{
		{`{"v":4,"id":1,"op":"describe"}`, wire.Request{ID: 1, Op: "describe"}},
		{openFrame, wire.Request{ID: 1, Op: "open", Test: "ledger", Seed: math.MaxUint64, NowNS: 1767225600000000000,
			Nodes: []string{"app"}, URLs: map[string]string{"api": "http://127.0.0.1:9000"}, DataDir: "/t/app",
			SharedDir: "/t/shared", RecordDir: "/rec/app", Bug: "withdraw"}},
		{`{"v":4,"id":2,"op":"open","seed":"0","nowNs":"9","nodes":[],"urls":{},"dataDir":"","bug":null,"restart":true}`,
			wire.Request{ID: 2, Op: "open", NowNS: 9, Nodes: []string{}, URLs: map[string]string{}, Restart: true}},
		{`{"v":4,"id":3,"op":"choices","nowNs":"7","calls":[` + callFrame + `,{"id":"llm#2","service":"llm","method":"POST","path":"/v1/chat","headers":{},"body":null,"started":false}]}`,
			wire.Request{ID: 3, Op: "choices", NowNS: 7, Calls: []wire.Call{call, {ID: "llm#2", Service: "llm", Method: "POST", Path: "/v1/chat", Headers: map[string][]string{}, Body: json.RawMessage(`null`)}}}},
		{`{"v":4,"id":4,"op":"check","nowNs":"9","calls":[]}`, wire.Request{ID: 4, Op: "check", NowNS: 9, Calls: []wire.Call{}}},
		{`{"v":4,"id":4,"op":"reply","node":"app","nowNs":"9","calls":[` + callFrame + `]}`,
			wire.Request{ID: 4, Op: "reply", Node: "app", NowNS: 9, Calls: []wire.Call{call}}},
		{actFrame, wire.Request{ID: 3, Op: "act", Node: "app", NowNS: 5, Action: json.RawMessage(`null`)}},
		{`{"v":4,"id":5,"op":"act","node":"app","nowNs":"18446744073709551615","action":{"n": 18446744073709551615, "s":"\u0061"},"schedules":{"platform":{"replay":[]},"runtime":{"strategy":"pct","seed":"18446744073709551615","depth":3,"points":8,"calls":2}}}`,
			wire.Request{ID: 5, Op: "act", Node: "app", NowNS: math.MaxUint64, Action: json.RawMessage(`{"n": 18446744073709551615, "s":"\u0061"}`),
				Runtime: &schedule.Schedule{Strategy: schedule.PCT, Seed: math.MaxUint64, Depth: 3, Points: 8, Calls: 2}}},
		{`{"v":4,"id":6,"op":"turn","node":"app","nowNs":"7","timers":true,"schedules":{"runtime":{"replay":[{"at":0,"pick":1,"among":["log","metrics"],"nth":2}],"calls":2}}}`,
			wire.Request{ID: 6, Op: "turn", Node: "app", NowNS: 7, Runtime: &schedule.Schedule{Calls: 2,
				Replay: []schedule.ReplayDecision{{Pick: 1, Among: []string{"log", "metrics"}, Nth: 2}}}}},
		{`{"v":4,"id":7,"op":"turn","node":"tui","nowNs":"7","deliver":{"seq":"5","conn":"tui/0","from":"server","to":"tui","kind":"end"},"schedules":{}}`,
			wire.Request{ID: 7, Op: "turn", Node: "tui", NowNS: 7, Deliver: json.RawMessage(`{"seq":"5","conn":"tui/0","from":"server","to":"tui","kind":"end"}`)}},
		{`{"v":4,"id":8,"op":"settle","node":"app","nowNs":"0"}`, wire.Request{ID: 8, Op: "settle", Node: "app"}},
		{`{"v":4,"id":9,"op":"evict","node":"app","nowNs":"1"}`, wire.Request{ID: 9, Op: "evict", Node: "app", NowNS: 1}},
		{" \t" + `{"op":"close","id":9007199254740991,"v":4}` + "\r\n", wire.Request{ID: 1<<53 - 1, Op: "close"}},
	} {
		t.Run(tc.want.Op, func(t *testing.T) {
			got, err := wire.Decode([]byte(tc.frame))
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Decode(%s) = %#v, %v; want %#v", tc.frame, got, err, tc.want)
			}
		})
	}
}

func refuseRequest(t *testing.T, frame string, id uint64) {
	t.Helper()
	got, err := wire.Decode([]byte(frame))
	if err == nil || got.ID != id {
		t.Errorf("Decode(%s) returned id %d, error %v; want id %d and error", frame, got.ID, err, id)
	}
}

func TestRejectInvalidRequestsAndKeepID(t *testing.T) {
	for _, frame := range []string{
		``, `null`, `[]`, `"not a frame"`, `{"v":4,"op":"describe"}`,
		`{"v":4,"ID":1,"op":"describe"}`, `{"v":4,"id":null,"op":"describe"}`,
		`{"v":4,"id":"1","op":"describe"}`, `{"v":4,"id":1.0,"op":"describe"}`,
		`{"v":4,"id":-1,"op":"describe"}`, `{"v":4,"id":9007199254740992,"op":"describe"}`,
		`{"nested":{"id":42},`, `{"text":"id: 42",`,
	} {
		refuseRequest(t, frame, 0)
	}
	for _, frame := range []string{
		`{"v":3,"id":1,"op":"describe"}`, `{"v":"4","id":1,"op":"close"}`, `{"id":1,"op":"close"}`,
		`{"v":4,"id":1}`, `{"v":4,"id":1,"op":"after"}`, `{"v":4,"id":1,"op":"close","v":4}`,
		`{"v":4,"id":1,"op":"describe","op":"close"}`, `{"v":4,"id":1,"op":"describe","node":null}`,
		`{"v":4,"id":1,"op":"close","seed":"1"}`, `{"v":4,"id":1,"op":"close"} {}`, `{"v":4,"id":1,`,
		`{"v":4,"id":1,"op":"choices","nowNs":"1"}`, `{"v":4,"id":1,"op":"choices","nowNs":"1","calls":null}`,
		`{"v":4,"id":1,"op":"check","nowNs":"1","calls":[],"calls":[]}`,
		`{"v":4,"id":1,"op":"check","nowNs":"1","calls":[],"serviceAction":null}`,
		`{"v":4,"id":1,"op":"reply","nowNs":"1","calls":[]}`, `{"v":4,"id":1,"op":"reply","node":"app","nowNs":"1","calls":[],"action":null}`,
		`{"v":4,"id":1,"op":"evict","node":"","nowNs":"1"}`, `{"v":4,"id":1,"op":"settle","node":"app"}`,
		`{"v":4,"id":1,"op":"act","node":"app","nowNs":"1","schedules":{}}`,
		`{"v":4,"id":1,"op":"act","node":"app","nowNs":"1","action":null}`,
		`{"v":4,"id":1,"op":"turn","node":"app","nowNs":"1","schedules":{}}`,
		`{"v":4,"id":1,"op":"turn","node":"app","nowNs":"1","timers":false,"schedules":{}}`,
		`{"v":4,"id":1,"op":"turn","node":"app","nowNs":"1","timers":true,"deliver":{},"schedules":{}}`,
		`{"v":4,"id":1,"op":"turn","node":"app","nowNs":"1","timers":true,"due":[],"schedules":{}}`,
	} {
		refuseRequest(t, frame, 1)
	}
	for _, n := range []string{`null`, `1`, `""`, `"00"`, `"01"`, `"+1"`, `"-1"`, `" 1"`, `"1.0"`, `"18446744073709551616"`} {
		refuseRequest(t, `{"v":4,"id":1,"op":"settle","node":"app","nowNs":`+n+`}`, 1)
	}
}

func TestRejectInvalidOpenAndCalls(t *testing.T) {
	for _, change := range [][2]string{
		{`"ledger"`, `null`}, {`"ledger"`, `""`}, {`"18446744073709551615"`, `1`},
		{`["app"]`, `["app","app"]`}, {`["app"]`, `[null]`}, {`["app"]`, `null`},
		{`"http://127.0.0.1:9000"`, `null`}, {`"/t/app"`, `null`}, {`"/t/shared"`, `null`}, {`"/rec/app"`, `null`},
		{`"bug":"withdraw",`, ``}, {`"withdraw"`, `false`}, {`false`, `null`}, {`"restart"`, `"Restart"`},
	} {
		refuseRequest(t, strings.Replace(openFrame, change[0], change[1], 1), 1)
	}
	for _, change := range [][2]string{
		{`"llm#1"`, `""`}, {`"llm"`, `null`}, {`"POST"`, `1`}, {`"/v1/chat"`, `""`},
		{`"content-type"`, `""`}, {`"application/json"`, `null`}, {`["a","b"]`, `["a"]`},
		{`["a","b"]`, `["a",null]`}, {`["a","b"]`, `1`}, {`"body":{"text":"hi"},`, ``},
		{`"hi"`, `-0.0`}, {`true`, `"true"`}, {`true`, `null`}, {`true`, `true,"extra":1`},
		{callFrame, `null`}, {callFrame, callFrame + `,` + callFrame},
	} {
		call := strings.Replace(callFrame, change[0], change[1], 1)
		refuseRequest(t, `{"v":4,"id":1,"op":"choices","nowNs":"1","calls":[`+call+`]}`, 1)
	}
}

func TestRejectInvalidSchedulesEvenForUnusedStreams(t *testing.T) {
	for _, stream := range []string{"platform", "runtime", "db"} {
		for _, bad := range []string{`null`, `{}`, `{"strategy":"pct","seed":"9","depth":1025}`, `{"strategy":"random","seed":"09"}`,
			`{"replay":[],"calls":0}`, `{"replay":[{"at":0,"pick":0,"extra":true}]}`, `{"strategy":"random","seed":"9","replay":[]}`} {
			frame := `{"v":4,"id":3,"op":"act","node":"app","nowNs":"5","action":null,"schedules":{"` + stream + `":` + bad + `}}`
			refuseRequest(t, frame, 3)
			refuseRequest(t, strings.NewReplacer(`"act"`, `"turn"`, `"action":null`, `"timers":true`).Replace(frame), 3)
		}
	}
	refuseRequest(t, strings.Replace(actFrame, `"db"`, `"later"`, 1), 3)
}

func TestDecodeReassembledFrameOwnsRawAction(t *testing.T) {
	action := `"` + strings.Repeat("a", 1<<20) + `"`
	frame := []byte(strings.Replace(actFrame, `null`, action, 1))
	r, err := wire.Decode(frame)
	clear(frame)
	if err != nil || !bytes.Equal(r.Action, []byte(action)) {
		t.Fatalf("lost reassembled action: %d bytes, %v", len(r.Action), err)
	}
}
