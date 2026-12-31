package wire_test

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/internal/wire"
)

func TestMarshalAppValues(t *testing.T) {
	neg := math.Copysign(0, -1)
	value := map[string]any{
		"z":    neg,
		"a":    []any{float32(neg), map[string]any{"n": neg}, -1, -0.5, -math.SmallestNonzeroFloat64, uint64(math.MaxUint64)},
		"text": `-0 & <tag>`,
		"raw":  json.RawMessage(`["-0",-0.00e+3,1e-0,-0.5]`),
	}
	const want = `{"a":[0,{"n":0},-1,-0.5,-5e-324,18446744073709551615],"raw":["-0",0,1e-0,-0.5],"text":"-0 & <tag>","z":0}`
	got, err := wire.Marshal(value)
	if err != nil || string(got) != want {
		t.Fatalf("Marshal = %s, %v; want %s", got, err, want)
	}
	if got, err := wire.Marshal(nil); err != nil || string(got) != "null" {
		t.Errorf("Marshal(nil) = %s, %v", got, err)
	}
	var nested any = "\xff"
	for range 40 {
		nested = []any{nested}
	}
	for _, v := range []any{math.NaN(), math.Inf(1), make(chan int), map[string]int{"__proto__": 1}, "\xff", []string{"\xff"}, nested, map[string]int{"\xff": 1}} {
		if got, err := wire.Marshal(v); err == nil {
			t.Errorf("Marshal(%#v) returned %s, want error", v, got)
		}
	}
}

func TestStrictJSON(t *testing.T) {
	// crates/tear-protocol/tests/validate_raw_json.rs and Swift MobileHostTests.
	for _, bad := range []string{
		`{"a":1,"\u0061":2}`, `{"\uD83D\uDE00":1,"😀":2}`, `[{"x":{"a":1,"a":2}}]`,
		`{"__proto__":1}`, `{"nested":[{"\u005f_proto__":{}}]}`, `1e309`, `-1e309`,
		`"\uD800"`, `"\uDFFF"`, `"\udfff\ud800"`, `"\ud800\u0021"`, `{"\uD800":1}`, "\"\xff\"",
	} {
		refuseRequest(t, strings.Replace(actFrame, "null", bad, 1), 3)
		if got, err := wire.Marshal(json.RawMessage(bad)); err == nil {
			t.Errorf("Marshal accepted %s as %s", bad, got)
		}
		if got, err := wire.Encode(wire.Reply{Result: json.RawMessage(bad)}); err == nil {
			t.Errorf("Encode accepted %s as %s", bad, got)
		}
	}
	for _, bad := range []string{`-0`, `-0.00`, `-0e5`, `-0E-1`, `-1e-400`, `{"a":[-0.0]}`} {
		refuseRequest(t, strings.Replace(actFrame, "null", bad, 1), 3)
	}
	for _, good := range []string{`"__proto__"`, `{"s":"\\ud800","t":"\uD83D\uDE00","q":"\"{-0}"}`, `[{"x":0},{"x":-1}]`,
		`0e999999`, `1e-400`, `-5e-324`, `1e308`, `18446744073709551616`, `"\ufffd"`, `"�"`} {
		r, err := wire.Decode([]byte(strings.Replace(actFrame, "null", good, 1)))
		if err != nil || string(r.Action) != good {
			t.Errorf("Decode action = %s, %v; want %s", r.Action, err, good)
		}
		if _, err := wire.Marshal(json.RawMessage(good)); err != nil {
			t.Errorf("Marshal rejected %s: %v", good, err)
		}
	}
}

func TestDepthCountsWholeFrame(t *testing.T) {
	for _, depth := range []int{63, 64, 65} {
		value := strings.Repeat("[", depth) + `"["` + strings.Repeat("]", depth)
		_, err := wire.Decode([]byte(strings.Replace(actFrame, "null", value, 1)))
		if (err == nil) != (depth < 64) {
			t.Errorf("Decode depth %d: %v", depth+1, err)
		}
		_, err = wire.Encode(wire.Reply{State: json.RawMessage(value)})
		if (err == nil) != (depth < 64) {
			t.Errorf("Encode depth %d: %v", depth+1, err)
		}
		_, err = wire.Marshal(json.RawMessage(value))
		if (err == nil) != (depth <= 64) {
			t.Errorf("Marshal depth %d: %v", depth, err)
		}
	}
}

func FuzzRawAction(f *testing.F) {
	for _, seed := range []string{`null`, `-0`, `{"k": 18446744073709551615}`, `["\ud800"]`, `"\""`, `{"a":1,"\u0061":2}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, action string) {
		frame := strings.Replace(actFrame, "null", action, 1)
		r, err := wire.Decode([]byte(frame))
		if err != nil {
			return
		}
		encoded, err := wire.Encode(wire.Reply{ID: r.ID, Result: r.Action})
		if err != nil || !json.Valid(encoded) || bytes.ContainsAny(encoded, "\r\n") {
			t.Fatalf("accepted action %s but couldn't reply with it: %s, %v", r.Action, encoded, err)
		}
	})
}
