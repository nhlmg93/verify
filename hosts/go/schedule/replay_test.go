package schedule_test

import (
	"math"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/schedule"
)

// StepSchedulerTests.swift: testLabelledReplayPicksClampInTheRecordedOrder.
func TestReplayClampVectors(t *testing.T) {
	pair, trio := tasks("a", "b"), tasks("a", "b", "c")
	duplicates := []schedule.Task{{ID: "1", Label: "w"}, {ID: "2", Label: "w"}, {ID: "3", Label: "x"}}
	for _, tc := range []struct {
		pool  []schedule.Task
		among []string
		pick  uint32
		want  string
	}{
		{pair, []string{"b", "a"}, 2, "a,a,a"},
		{pair, []string{"b", "a"}, math.MaxUint32, "a,a,a"},
		{pair, []string{"a", "b"}, 2, "b,b,b"},
		{trio, []string{"c", "b", "a"}, 3, "a,a,a"},
		{trio, []string{"b", "c", "a"}, 5, "a,a,a"},
		{duplicates, []string{"w", "x", "w"}, 7, "2,2,2"},
		{duplicates, []string{"x", "w", "w"}, math.MaxUint32, "2,2,2"},
		{pair, nil, 7, "b,b,b"},
		{pair, nil, math.MaxUint32, "b,b,b"},
		{pair, []string{"b", "a"}, 1, "a,a,a"},
		{pair, []string{"b", "a"}, 0, "b,b,b"},
	} {
		var s schedule.Scheduler
		plan := &schedule.Schedule{Replay: []schedule.ReplayDecision{{Pick: tc.pick, Among: tc.among}}}
		if got := draws(&s, plan, tc.pool, 3); got != tc.want {
			t.Errorf("among %v pick %d ran %s, want %s", tc.among, tc.pick, got, tc.want)
		}
	}
}

// Rust's label_addressing_survives_an_extra_choice_point_earlier: two new
// choices move the race, and both task IDs have also changed.
func TestReplayIdentityAndOccurrence(t *testing.T) {
	var s schedule.Scheduler
	race := []schedule.Task{{ID: "1", Label: "charge"}, {ID: "2", Label: "cashback"}}
	s.Pick(race)
	s.Pick(race)
	log := s.Log()
	log.Decisions[1].Pick = 1
	saved := log.Addressed()
	checkJSON(t, saved, `[{"at":1,"pick":1,"among":["charge","cashback"],"nth":2}]`)
	audit := []schedule.Task{{ID: "1", Label: "audit-a"}, {ID: "2", Label: "audit-b"}}
	moved := []schedule.Task{{ID: "3", Label: "charge"}, {ID: "4", Label: "cashback"}}
	for _, want := range []string{"cashback", "charge"} {
		s.Begin(&schedule.Schedule{Replay: saved})
		s.Pick(audit)
		s.Pick(audit)
		if s.Pick(moved) != 0 || (len(s.Unmatched()) == 1) != (want == "cashback") {
			t.Fatal("wrong occurrence matched")
		}
		if got := moved[s.Pick(moved)].Label; got != want || len(s.Unmatched()) != 0 {
			t.Fatalf("ran %s, want %s", got, want)
		}
		saved[0].Among, saved[0].Nth = nil, 0
	}
}

func TestReplayPrecedenceAndMissingLabels(t *testing.T) {
	var s schedule.Scheduler
	s.Begin(decode(t, `{"replay":[
		{"at":0,"pick":1},
		{"at":9,"pick":0,"among":["a","b"]},
		{"at":9,"pick":1,"among":["a","b"]},
		{"at":1,"pick":1,"among":["old-a","old-b"]},
		{"at":2,"pick":1,"among":[]},
		{"at":3,"pick":1},
		{"at":3,"pick":0}
	]}`))
	for point, want := range []int{0, 0, 0, 1, 1} {
		if got := s.Pick(tasks("a", "b")); got != want {
			t.Fatalf("choice %d ran %d, want %d", point, got, want)
		}
	}
	checkJSON(t, s.Unmatched(), `[{"at":9,"pick":1,"among":["a","b"]},{"at":1,"pick":1,"among":["old-a","old-b"]},{"at":2,"pick":1,"among":[]}]`)
}

func TestReplayNamesAreUnambiguous(t *testing.T) {
	var s schedule.Scheduler
	s.Begin(decode(t, `{"replay":[{"at":0,"pick":1,"among":["a\u0000b","c"]}]}`))
	if s.Pick(tasks("a", "b\x00c")) != 0 || s.Pick(tasks("a\x00b", "c")) != 1 {
		t.Fatal("distinct name multisets with embedded NULs shared a replay address")
	}
}
