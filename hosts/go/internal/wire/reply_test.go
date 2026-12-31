package wire_test

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/internal/wire"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

// Whole-frame goldens from crates/tear-protocol/tests/v4.rs
// (describe_and_act_reply_changes_round_trip) and Swift ProtocolTests.swift.
func TestEncodeHostV4(t *testing.T) {
	deadline := uint64(math.MaxUint64)
	for _, tc := range []struct {
		name  string
		reply wire.Reply
		want  string
	}{
		{"passed check", wire.Reply{ID: 1, State: json.RawMessage(`{"committed":0}`)},
			`{"v":4,"id":1,"ok":true,"idle":true,"out":[],"nextTimerNs":null,"timers":{},"events":[],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[],"forced":0}},"nodes":[],"state":{"committed":0}}`},
		{"failed check", wire.Reply{ID: 2, Error: &wire.HostError{Kind: "assert", Message: "busy-agrees: true != false",
			Failure: &wire.Failure{Name: "busy-agrees", Message: "true != false", Expected: json.RawMessage(`false`), Observed: json.RawMessage(`true`)}}, State: json.RawMessage(`{"committed":0}`)},
			`{"v":4,"id":2,"ok":false,"error":{"kind":"assert","message":"busy-agrees: true != false","failure":{"name":"busy-agrees","message":"true != false","expected":false,"observed":true}},"idle":true,"out":[],"nextTimerNs":null,"timers":{},"events":[],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[],"forced":0}},"nodes":[],"state":{"committed":0}}`},
		{"act commands", wire.Reply{ID: 5, Commands: []json.RawMessage{
			json.RawMessage(`{"serviceReply":{"service":"llm","call":"llm#1","part":{"kind":"end"}}}`),
			json.RawMessage(`{"env":{"kind":"advance","by":{"ms":10}}}`)}, State: json.RawMessage(`{"n":1}`)},
			`{"v":4,"id":5,"ok":true,"idle":true,"out":[],"nextTimerNs":null,"timers":{},"events":[],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[],"forced":0}},"nodes":[],"commands":[{"serviceReply":{"service":"llm","call":"llm#1","part":{"kind":"end"}}},{"env":{"kind":"advance","by":{"ms":10}}}],"state":{"n":1}}`},
		{"quiet", wire.Reply{ID: 11, Node: "app"},
			`{"v":4,"id":11,"ok":true,"idle":true,"out":[],"nextTimerNs":null,"timers":{"app":null},"events":[],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[],"forced":0}},"nodes":[]}`},
		{"known bug", wire.Reply{ID: 4, Error: &wire.HostError{Kind: "assert", Message: "committed-agrees: 1 != 2", Stack: "at check (test.ts:9:3)",
			Failure: &wire.Failure{Name: "committed-agrees", Message: "1 != 2", Expected: json.RawMessage(`2`), Observed: json.RawMessage(`1`), Pattern: json.RawMessage(`{"committed":2}`), KnownBug: true, Issue: "TICKET-1"}}},
			`{"v":4,"id":4,"ok":false,"error":{"kind":"assert","message":"committed-agrees: 1 != 2","stack":"at check (test.ts:9:3)","failure":{"name":"committed-agrees","message":"1 != 2","expected":2,"observed":1,"pattern":{"committed":2},"knownBug":true,"issue":"TICKET-1"}},"idle":true,"out":[],"nextTimerNs":null,"timers":{},"events":[],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[],"forced":0}},"nodes":[]}`},
		{"defect", wire.Reply{ID: 9, Error: &wire.HostError{Kind: "defect", Message: "<boom>\n\"x\""}, State: json.RawMessage(`null`)},
			`{"v":4,"id":9,"ok":false,"error":{"kind":"defect","message":"<boom>\n\"x\""},"idle":true,"out":[],"nextTimerNs":null,"timers":{},"events":[],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[],"forced":0}},"nodes":[],"state":null}`},
		{"runtime and timers", wire.Reply{ID: 6, Node: "client", NextTimerNS: &deadline, Result: json.RawMessage(`null`),
			Events:  []wire.Event{{Node: "client", Name: "sent", TimeNS: 7, Data: json.RawMessage(`{"n":1}`)}, {Node: "client", Name: "got", TimeNS: math.MaxUint64, Data: json.RawMessage(`null`)}},
			Runtime: schedule.Log{Decisions: []schedule.Decision{{Pick: 1, Runnable: []string{"1", "2"}}}, Labels: map[string]string{"2": "charge", "1": "cashback"}, Forced: 3}},
			`{"v":4,"id":6,"ok":true,"result":null,"idle":true,"out":[],"nextTimerNs":"18446744073709551615","timers":{"client":"18446744073709551615"},"events":[{"node":"client","name":"sent","tNs":"7","data":{"n":1}},{"node":"client","name":"got","tNs":"18446744073709551615","data":null}],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[{"pick":1,"runnable":["1","2"]}],"labels":{"1":"cashback","2":"charge"},"forced":3}},"nodes":[]}`},
		{"labels after state", wire.Reply{ID: 10, Node: "app", Result: json.RawMessage(`null`), Commands: []json.RawMessage{json.RawMessage(`{"env":{"kind":"hold"}}`)},
			Labels: []wire.Label{{Tag: "rewrite-interrupted"}, {Tag: "phase-b", Category: "phase"}}, State: json.RawMessage(`{"ok":true}`)},
			`{"v":4,"id":10,"ok":true,"result":null,"idle":true,"out":[],"nextTimerNs":null,"timers":{"app":null},"events":[],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":{"decisions":[],"forced":0}},"nodes":[],"commands":[{"env":{"kind":"hold"}}],"state":{"ok":true},"labels":[{"tag":"rewrite-interrupted"},{"tag":"phase-b","category":"phase"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := wire.Encode(tc.reply)
			if err != nil || string(got) != tc.want {
				t.Fatalf("Encode error: %v\n got: %s\nwant: %s", err, got, tc.want)
			}
		})
	}
}

func TestEncodeRawJSONRemainsOneLine(t *testing.T) {
	const raw = `{"k": 18446744073709551615, "escaped":"\u0061", "link":"a>b"}`
	got, err := wire.Encode(wire.Reply{Result: json.RawMessage(raw), State: json.RawMessage("{\n\"x\": 1\r\n}"),
		Commands: []json.RawMessage{json.RawMessage(`{"send":{"host":"h","action":null,"id":"h#1"}}`)}})
	if err != nil || !strings.Contains(string(got), `"result":`+raw) || !strings.Contains(string(got), `"state":{"x":1}`) || strings.ContainsAny(string(got), "\r\n") {
		t.Fatalf("Encode = %s, %v", got, err)
	}
}

func TestRejectInvalidReply(t *testing.T) {
	badLog := schedule.Log{Decisions: []schedule.Decision{{Pick: 1, Runnable: []string{"only"}}}}
	labels := make([]wire.Label, 65)
	for i := range labels {
		labels[i] = wire.Label{Tag: strconv.Itoa(i)}
	}
	for _, r := range []wire.Reply{
		{ID: 1 << 53}, {Node: "\xff"}, {Node: "__proto__"}, {Runtime: badLog},
		{Result: json.RawMessage{}}, {State: json.RawMessage(`1,"unexpected":true`)},
		{Events: []wire.Event{{Data: json.RawMessage(`{"x":1,"x":2}`)}}},
		{Error: &wire.HostError{Kind: "unknown"}}, {Error: &wire.HostError{Kind: "assert"}},
		{Error: &wire.HostError{Kind: "defect", Failure: &wire.Failure{}}},
		{Error: &wire.HostError{Kind: "assert", Failure: &wire.Failure{Pattern: json.RawMessage(`1e400`)}}},
		{Error: &wire.HostError{Kind: "protocol"}, Result: json.RawMessage(`null`)},
		{Error: &wire.HostError{Kind: "protocol"}, Labels: labels[:1]}, {Labels: labels},
		{Labels: []wire.Label{{Tag: ""}}}, {Labels: []wire.Label{{Tag: strings.Repeat("é", 513)}}},
		{Labels: []wire.Label{{Tag: "x", Category: strings.Repeat("x", 257)}}},
		{Labels: []wire.Label{{Tag: "same"}, {Category: "events", Tag: "same"}}},
	} {
		if got, err := wire.Encode(r); err == nil || got != nil {
			t.Errorf("accepted invalid reply: %s", got)
		}
	}
}

func TestRejectInvalidCommands(t *testing.T) {
	// v4.rs: driver_act_results_round_trip_commands (same Command wire type).
	for _, raw := range []string{
		`null`, `{}`, `{"send":{"host":"","action":null,"id":"x"}}`, `{"send":{"host":"h","action":null,"id":""}}`,
		`{"send":{"host":"h","action":null,"id":"x","extra":1}}`, `{"send":{"host":"h","id":"x"}}`,
		`{"serviceReply":{"service":"","call":"c","part":null}}`, `{"serviceReply":{"service":"s","call":"","part":null}}`,
		`{"env":null}`, `{"env":{"kind":""}}`, `{"send":{"host":"h","action":null,"id":"x"},"env":{"kind":"advance"}}`,
	} {
		if _, err := wire.Encode(wire.Reply{Commands: []json.RawMessage{json.RawMessage(raw)}}); err == nil {
			t.Errorf("accepted invalid command %s", raw)
		}
	}
	send := json.RawMessage(`{"send":{"host":"h","action":null,"id":"x"}}`)
	if _, err := wire.Encode(wire.Reply{Commands: []json.RawMessage{send, send}}); err == nil {
		t.Fatal("accepted duplicate send id")
	}
}
