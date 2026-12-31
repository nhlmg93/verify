package schedule_test

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func decode(t *testing.T, wire string) *schedule.Schedule {
	t.Helper()
	var s schedule.Schedule
	if err := json.Unmarshal([]byte(wire), &s); err != nil {
		t.Fatalf("decode %s: %v", wire, err)
	}
	return &s
}

func checkJSON(t *testing.T, value any, want string) {
	t.Helper()
	got, err := json.Marshal(value)
	if err != nil || string(got) != want {
		t.Fatalf("wire = %s, %v; want %s", got, err, want)
	}
}

func TestScheduleWire(t *testing.T) {
	for _, wire := range []string{
		`{"strategy":"pct","seed":"9","points":8}`,
		`{"strategy":"pct","seed":"11400714819323198485","depth":2,"points":8,"calls":2}`,
		`{"strategy":"random","seed":"0"}`,
		`{"strategy":"pct","seed":"18446744073709551615","depth":1024,"points":4294967295}`,
		`{"replay":[]}`,
		`{"replay":[{"at":0,"pick":1,"among":["charge","cashback"],"nth":1}],"calls":2}`,
		`{"replay":[{"at":0,"pick":1},{"at":4294967295,"pick":4294967295,"among":[],"nth":4294967295}]}`,
	} {
		checkJSON(t, decode(t, wire), wire)
	}
	s := decode(t, `{"calls":2,"seed":"18446744073709551615","strategy":"random"}`)
	if s.Calls != 2 || s.Seed != math.MaxUint64 || s.Strategy != schedule.Random {
		t.Fatalf("strategy = %+v", s)
	}
	if err := json.Unmarshal([]byte(`{"replay":[{"at":0,"pick":1,"among":["\ud83d\udc31","\\ud800"]}]}`), s); err != nil {
		t.Fatal(err)
	}
	if s.Calls != 0 || s.Strategy != "" || s.Seed != 0 {
		t.Fatalf("reused destination retained previous strategy: %+v", s)
	}
	checkJSON(t, s, `{"replay":[{"at":0,"pick":1,"among":["🐱","\\ud800"]}]}`)
	checkJSON(t, schedule.Schedule{}, `{"replay":[]}`)
}

// Includes the bad seed and unknown-field cases in tear-protocol's det_protocol.rs
// and wire.rs, plus JSON inputs Go's default struct decoder silently accepts.
func TestMalformedScheduleWire(t *testing.T) {
	for _, wire := range []string{
		`null`, `[]`, `{}`, `{"calls":2}`, `{"replay":null}`, `{"replay":{}}`,
		`{"replay":[],"calls":0}`, `{"replay":[],"calls":null}`, `{"replay":[],"calls":1.0}`,
		`{"replay":[],"calls":4294967296}`, `{"replay":[],"Calls":1}`, `{"replay":[],"seed":"9"}`,
		`{"replay":[],"depth":1}`, `{"replay":[],"points":8}`, `{"replay":[],"repl\u0061y":[]}`,
		`{"strategy":"random","seed":"9","replay":[]}`, `{"strategy":"pct","seed":"9","dpeth":3}`,
		`{"strategy":"invalid","seed":"9"}`, `{"Strategy":"pct","seed":"9"}`, `{"strategy":"pct"}`,
		`{"strategy":"random","seed":""}`, `{"strategy":"random","seed":7}`, `{"strategy":"random","seed":null}`,
		`{"strategy":"random","seed":"007"}`, `{"strategy":"random","seed":"+7"}`, `{"strategy":"random","seed":"-1"}`,
		`{"strategy":"random","seed":"18446744073709551616"}`, `{"strategy":"random","seed":"7","seed":"8"}`,
		`{"strategy":"pct","seed":"9","depth":0}`, `{"strategy":"pct","seed":"9","depth":1025}`,
		`{"strategy":"pct","seed":"9","points":0}`, `{"strategy":"random","seed":"9","calls":-1}`,
		`{"replay":[null]}`, `{"replay":[[]]}`, `{"replay":[{"at":0}]}`, `{"replay":[{"pick":0}]}`,
		`{"replay":[{"at":0,"pick":0,"label":"a"}]}`, `{"replay":[{"at":0,"pick":0,"pick":1}]}`,
		`{"replay":[{"at":-1,"pick":0}]}`, `{"replay":[{"at":-0,"pick":0}]}`, `{"replay":[{"at":0,"pick":null}]}`,
		`{"replay":[{"at":0,"pick":4294967296}]}`, `{"replay":[{"at":0,"pick":1,"nth":0}]}`,
		`{"replay":[{"at":0,"pick":1,"among":null}]}`, `{"replay":[{"at":0,"pick":1,"among":[null]}]}`,
		`{"replay":[{"at":0,"pick":1,"among":[1]}]}`, `{"replay":[{"at":0,"pick":1,"among":["\ud800"]}]}`,
		`{"replay":[{"at":0,"pick":1,"among":["\ud800\u0041"]}]}`, `{"replay":[{"at":0,"pick":1,"among":["\udfff"]}]}`,
		`{"replay":[{"at":0,"pick":1,"among":["` + "\xff" + `"]}]}`,
	} {
		s := schedule.Schedule{Calls: 7}
		if err := json.Unmarshal([]byte(wire), &s); err == nil || s.Calls != 7 {
			t.Errorf("decode %q = %+v, %v; want rejection without overwriting the schedule", wire, s, err)
		}
	}
}

// Exact stream bytes from crates/tear-protocol/tests/v4.rs,
// db_schedules_and_decisions_pin_the_wire_bytes.
func TestScheduleLogWire(t *testing.T) {
	checkJSON(t, schedule.Log{}, `{"decisions":[],"forced":0}`)
	var s schedule.Scheduler
	s.Begin(decode(t, `{"replay":[{"at":0,"pick":1}]}`))
	tasks := []schedule.Task{{ID: "2000001", Label: "c2: UPDATE accounts"}, {ID: "1000001", Label: "c1: UPDATE accounts"}}
	if got := s.Pick(tasks); got != 0 {
		t.Fatalf("caller index = %d; want 0", got)
	}
	checkJSON(t, s.Log(), `{"decisions":[{"pick":1,"runnable":["1000001","2000001"]}],"labels":{"1000001":"c1: UPDATE accounts","2000001":"c2: UPDATE accounts"},"forced":0}`)
}
