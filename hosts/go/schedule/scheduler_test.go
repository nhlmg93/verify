package schedule_test

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func tasks(ids ...string) []schedule.Task {
	runnable := make([]schedule.Task, len(ids))
	for i, id := range ids {
		runnable[i].ID = id
	}
	return runnable
}

func draws(s *schedule.Scheduler, plan *schedule.Schedule, runnable []schedule.Task, count int) string {
	s.Begin(plan)
	ids := make([]string, count)
	for i := range ids {
		ids[i] = runnable[s.Pick(runnable)].ID
	}
	return strings.Join(ids, ",")
}

// Pinned by matches_the_typescript_scheduler_draws in tear-protocol/src/step.rs
// and StepSchedulerTests.swift. Check both caller indices and wire decisions.
func TestSchedulerDecisionVectors(t *testing.T) {
	random := decode(t, `{"strategy":"random","seed":"42"}`)
	pct := decode(t, `{"strategy":"pct","seed":"18446744073709551615","depth":3,"points":6}`)
	three := tasks("1", "2", "3")
	mixed := tasks("1a", "2", "10", "00", "0")
	for _, tc := range []struct {
		plan *schedule.Schedule
		pool []schedule.Task
		want string
	}{
		{random, three, "3,3,1,1,3,1,1,2,1,2"},
		{pct, three, "1,1,3,3,3,3,3,3,3,3"},
		{random, mixed, "1a,2,0,10,0,10,10,2,1a,2"},
		{pct, mixed, "0,0,2,1a,2,2,2,2,2,2"},
	} {
		var s schedule.Scheduler
		original := slices.Clone(tc.pool)
		s.Begin(tc.plan)
		for point, want := range strings.Split(tc.want, ",") {
			s.Pick([]schedule.Task{{ID: "forced", Label: "never logged"}})
			if got := tc.pool[s.Pick(tc.pool)].ID; got != want {
				t.Fatalf("%s %v point %d ran %s, want %s", tc.plan.Strategy, tc.pool, point, got, want)
			}
		}
		log := s.Log()
		if !slices.Equal(tc.pool, original) || log.Forced != 10 || len(log.Labels) != 0 || len(log.Decisions) != 10 {
			t.Fatalf("tasks = %v; log = %+v", tc.pool, log)
		}
		for i, want := range strings.Split(tc.want, ",") {
			d := log.Decisions[i]
			if d.Runnable[d.Pick] != want {
				t.Fatalf("point %d logged %+v, want %s", i, d, want)
			}
		}
		// Both identity and position replays must produce the entire log, not
		// just the same winning IDs. Forced points never shift addresses.
		replay := &schedule.Schedule{Replay: log.Addressed()}
		for range 2 {
			if got := draws(&s, replay, tc.pool, 10); got != tc.want || !reflect.DeepEqual(s.Log().Decisions, log.Decisions) {
				t.Fatalf("replay %+v ran %s, want %s", replay, got, tc.want)
			}
			for i := range replay.Replay {
				replay.Replay[i].Among = nil
				replay.Replay[i].Nth = 0
			}
		}
	}
}

func TestSchedulerDefaultOrder(t *testing.T) {
	var s schedule.Scheduler
	if s.Pick(tasks("7")) != 0 || s.Pick(tasks("10", "9")) != 1 {
		t.Fatal("zero scheduler did not select the lowest numeric ID")
	}
	checkJSON(t, s.Log(), `{"decisions":[{"pick":0,"runnable":["9","10"]}],"forced":1}`)
	want := tasks("0", "00", "2", "02", "10", "18446744073709551616", "", "+1", "1a", "e\u0301", "é", "٢")
	pool := slices.Clone(want)
	for range 2 {
		slices.Reverse(pool)
		if got := s.Order(pool); !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
	s.Begin(nil)
	checkJSON(t, s.Log(), `{"decisions":[],"forced":0}`)
	defer func() {
		if recover() == nil {
			t.Error("empty runnable set did not panic")
		}
	}()
	s.Pick(nil)
}

func TestPCTDefaultsAndDepthCap(t *testing.T) {
	pool := tasks("1a", "2", "10", "00", "0")
	run := func(s *schedule.Scheduler, depth, points uint32) string {
		return draws(s, &schedule.Schedule{Strategy: schedule.PCT, Seed: math.MaxUint64, Depth: depth, Points: points}, pool, 12)
	}
	var s schedule.Scheduler
	if run(&s, 0, 0) != run(&s, 2, 8) || run(&s, 1, 1) != "0,0,0,0,0,0,0,0,0,0,0,0" {
		t.Fatal("missing PCT defaults or a change point at depth 1")
	}
	capped := run(&s, 1024, 6)
	custom := schedule.New(schedule.Options{PCTDepth: 1_000_000, PCTExpectedPoints: 6})
	if schedule.MaxPCTDepth != 1024 || run(&s, 1_000_000, 6) != capped || run(custom, 0, 0) != capped {
		t.Fatal("PCT depth above the wire limit must clamp to 1024")
	}
}

// Continuation vectors in StepSchedulerTests.swift. A turn keeps the act's
// demotions and strategy state but starts its own log and replay positions.
func TestSchedulerContinuation(t *testing.T) {
	var s schedule.Scheduler
	plan := decode(t, `{"strategy":"pct","seed":"6","depth":2,"points":2,"calls":2}`)
	s.Begin(plan)
	if s.ExpectedCalls() != 2 || s.Pick(tasks("1", "2", "3")) != 2 {
		t.Fatal("act: want two calls and task 3")
	}
	s.Pick(tasks("1"))
	s.Continue(decode(t, `{"strategy":"pct","seed":"6","depth":2,"points":8}`))
	if s.ExpectedCalls() != 1 || s.Pick(tasks("2", "3")) != 0 {
		t.Fatal("turn reused the act's change point")
	}
	checkJSON(t, s.Log(), `{"decisions":[{"pick":0,"runnable":["2","3"]}],"forced":0}`)
	s.Begin(plan)
	if s.Pick(tasks("1", "2", "3")) != 2 {
		t.Fatal("new step did not reset the strategy")
	}
	if draws(&s, decode(t, `{"replay":[{"at":0,"pick":1}]}`), tasks("1", "2"), 1) != "2" {
		t.Fatal("act did not demote 1")
	}
	s.Continue(&schedule.Schedule{})
	if s.Pick(tasks("1", "3")) != 1 {
		t.Fatal("turn lost demotion of 1")
	}
	s.Begin(nil)
	if s.Pick(tasks("1", "3")) != 0 {
		t.Fatal("demotion persisted into next step")
	}
	pool := tasks("1", "2", "3")
	s.Begin(&schedule.Schedule{Strategy: schedule.Random, Seed: 42})
	for _, id := range "3311311212" {
		if got := pool[s.Pick(pool)].ID; got != string(id) {
			t.Fatalf("random continuation picked %s, want %c", got, id)
		}
		s.Continue(&schedule.Schedule{Strategy: schedule.Random, Seed: 1})
	}
}

func TestSchedulerSnapshots(t *testing.T) {
	var s schedule.Scheduler
	plan := decode(t, `{"replay":[{"at":0,"pick":1,"among":["a","b"]}]}`)
	s.Begin(plan)
	plan.Replay[0].Among[1] = "changed"
	s.Unmatched()[0].Among[1] = "also changed"
	pool := []schedule.Task{{ID: "1", Label: "a"}, {ID: "2", Label: "b"}}
	if s.Pick(pool) != 1 || len(s.Unmatched()) != 0 {
		t.Fatal("mutating input or Unmatched changed replay")
	}
	log := s.Log()
	log.Decisions[0].Pick = 0
	log.Decisions[0].Runnable[0] = "changed"
	log.Labels["1"] = "changed"
	pool[1].ID = "changed"
	checkJSON(t, s.Log(), `{"decisions":[{"pick":1,"runnable":["1","2"]}],"labels":{"1":"a","2":"b"},"forced":0}`)
}

func TestSchedulerConcurrentAccess(t *testing.T) {
	var s schedule.Scheduler
	pool := []schedule.Task{{ID: "b"}, {ID: "a", Label: "worker"}}
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			for range 32 {
				s.Pick(pool)
				s.Pick(pool[:1])
				log := s.Log()
				if log.Forced > uint64(len(log.Decisions)) || log.Labels["a"] != "worker" {
					t.Errorf("inconsistent snapshot: %+v", log)
				}
			}
		}()
	}
	group.Wait()
	if choices, forced := s.Progress(); choices != 256 || forced != 256 {
		t.Fatalf("progress = %d, %d; want 256, 256", choices, forced)
	}
}
