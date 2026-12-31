package gosim

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func newChooser(seed uint64, plan *schedule.Schedule) (*chooser, *schedule.Scheduler) {
	scheduler := new(schedule.Scheduler)
	scheduler.Begin(plan)
	rngSeed := schedule.SplitMix64(seed)
	return &chooser{
		scheduler: scheduler,
		rng:       rand.New(&rngSeed),
		counts:    make(map[string]int),
	}, scheduler
}

func TestChooserEntropyIsDeterministicAndUnbudgeted(t *testing.T) {
	draw := func(seed uint64) []int {
		c, scheduler := newChooser(seed, nil)
		before := scheduler.Revision()
		var values []int
		for i := 0; i < 24; i++ {
			kind := []string{"seed", "map", "map.free", "rand"}[i%4]
			width := []int{100, 7, 65536, 10}[i%4]
			value, err := c.choose(kind, width)
			if err != nil {
				t.Fatalf("%s/%d: %v", kind, width, err)
			}
			if value < 0 || value >= width {
				t.Fatalf("%s/%d returned %d", kind, width, value)
			}
			values = append(values, value)
		}
		if scheduler.Revision() != before || len(scheduler.Log().Decisions) != 0 {
			t.Fatal("entropy choices advanced the scheduler")
		}
		if len(c.counts) != 0 || c.points != 0 || c.slots != 0 {
			t.Fatalf("entropy choices consumed scheduled budget: %+v", c)
		}
		return values
	}
	first, second := draw(17), draw(17)
	if !slices.Equal(first, second) {
		t.Fatalf("same seed drew %v then %v", first, second)
	}
	if other := draw(18); slices.Equal(first, other) {
		t.Fatalf("different seeds drew the same values: %v", first)
	}
	// Entropy draws are not bounded by the scheduled-decision budget.
	c, _ := newChooser(1, nil)
	for i := 0; i < maxDecisions+100; i++ {
		if _, err := c.choose("rand", 8); err != nil {
			t.Fatalf("entropy draw %d failed: %v", i, err)
		}
	}
}

func TestChooserRejectsInvalidChoicesWithoutSpendingBudget(t *testing.T) {
	cases := []struct {
		kind  string
		width int
	}{
		{"", 1},
		{"work", 0},
		{"work", -1},
		{"work", 1<<32 + 1},
		{strings.Repeat("k", maxKindBytes+1), 2},
		{"a\x00b", 2},
		{"a\rb", 2},
		{"a\nb", 2},
	}
	for _, tc := range cases {
		c, scheduler := newChooser(5, nil)
		before := scheduler.Revision()
		value, err := c.choose(tc.kind, tc.width)
		if err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("choose(%q, %d) = %d, %v; want invalid error", tc.kind, tc.width, value, err)
		}
		if value != 0 || c.points != 0 || c.slots != 0 || len(c.counts) != 0 || scheduler.Revision() != before {
			t.Fatalf("invalid choice %q/%d changed state: %+v revision %d->%d", tc.kind, tc.width, c, before, scheduler.Revision())
		}
	}
	// The maximum kind length and width two are still valid.
	c, _ := newChooser(5, nil)
	if value, err := c.choose(strings.Repeat("k", maxKindBytes), 2); err != nil || value < 0 || value > 1 {
		t.Fatalf("boundary valid choice = %d, %v", value, err)
	}
}

func TestChooserBoundsDecisionsAndSlots(t *testing.T) {
	c, scheduler := newChooser(3, nil)
	for i := 0; i < maxDecisions; i++ {
		if _, err := c.choose("point", 1); err != nil {
			t.Fatalf("decision %d: %v", i, err)
		}
	}
	if c.points != maxDecisions || c.counts["point"] != maxDecisions {
		t.Fatalf("points = %d counts = %+v", c.points, c.counts)
	}
	before := scheduler.Revision()
	if _, err := c.choose("point", 1); err == nil || !strings.Contains(err.Error(), "4096 decisions") {
		t.Fatalf("decision past cap = %v", err)
	}
	if c.points != maxDecisions || c.counts["point"] != maxDecisions || c.slots != maxDecisions || scheduler.Revision() != before {
		t.Fatal("failed decision changed chooser or scheduler state")
	}

	// One call may take the whole slot budget, but not exceed it.
	c, _ = newChooser(3, nil)
	if _, err := c.choose("wide", maxSlots-1); err != nil {
		t.Fatalf("first slot spend: %v", err)
	}
	if _, err := c.choose("extra", 2); err == nil || !strings.Contains(err.Error(), "65536 total options") {
		t.Fatalf("slot overflow = %v", err)
	}
	if c.points != 1 || c.slots != maxSlots-1 || c.counts["extra"] != 0 {
		t.Fatalf("failed slot spend changed choices: %+v", c)
	}
	if _, err := c.choose("extra", 1); err != nil {
		t.Fatalf("exact slot budget: %v", err)
	}
	if c.slots != maxSlots {
		t.Fatalf("slots = %d, want %d", c.slots, maxSlots)
	}
	if _, err := c.choose("more", 1); err == nil {
		t.Fatal("choice past slot budget succeeded")
	}
}

func TestChooserDeterministicAndReplayable(t *testing.T) {
	steps := []struct {
		kind string
		n    int
	}{
		{"work", 4},
		{"work", 4},
		{"seed", 100}, // entropy: must not enter the scheduler log or counts
		{"read", 2},
		{"work", 3},
		{"rand", 10},
		{"write", 2},
	}
	run := func(plan *schedule.Schedule) ([]int, map[string]int, schedule.Log) {
		c, scheduler := newChooser(99, plan)
		values := make([]int, len(steps))
		for i, step := range steps {
			value, err := c.choose(step.kind, step.n)
			if err != nil {
				t.Fatalf("%s/%d: %v", step.kind, step.n, err)
			}
			if value < 0 || value >= step.n {
				t.Fatalf("%s/%d chose %d", step.kind, step.n, value)
			}
			values[i] = value
		}
		counts := make(map[string]int, len(c.counts))
		for kind, count := range c.counts {
			counts[kind] = count
		}
		return values, counts, scheduler.Log()
	}

	first, firstCounts, firstLog := run(&schedule.Schedule{Strategy: schedule.Random, Seed: 4})
	second, secondCounts, secondLog := run(&schedule.Schedule{Strategy: schedule.Random, Seed: 4})
	if !slices.Equal(first, second) || !reflect.DeepEqual(firstCounts, secondCounts) || !reflect.DeepEqual(firstLog, secondLog) {
		t.Fatalf("same seed differed: %v/%v vs %v/%v", first, firstCounts, second, secondCounts)
	}
	wantCounts := map[string]int{"work": 3, "read": 1, "write": 1}
	if !reflect.DeepEqual(firstCounts, wantCounts) {
		t.Fatalf("counts = %v, want %v", firstCounts, wantCounts)
	}
	if len(firstLog.Decisions) != 5 {
		t.Fatalf("logged %d decisions, want 5", len(firstLog.Decisions))
	}
	if len(firstLog.Labels) != 15 {
		t.Fatalf("logged %d labels, want 15 scheduled slots", len(firstLog.Labels))
	}
	for id, label := range firstLog.Labels {
		if strings.HasPrefix(label, "seed:") || strings.HasPrefix(label, "rand:") {
			t.Fatalf("entropy draw %s entered scheduler label %q", id, label)
		}
	}
	if got := firstLog.Labels["0"]; got != "work:0" {
		t.Fatalf("slot 0 label = %q, want work:0", got)
	}
	if got := firstLog.Labels["2"]; got != "work:2" {
		t.Fatalf("slot 2 label = %q, want work:2", got)
	}

	// Replay the logged deviations with the same steps but a different strategy
	// seed (replay replaces the strategy) and preserve both values and counts.
	replay := &schedule.Schedule{Replay: firstLog.Addressed()}
	if len(replay.Replay) == 0 {
		t.Fatal("test seed produced no replay deviations")
	}
	replayed, replayCounts, replayLog := run(replay)
	if !slices.Equal(first, replayed) || !reflect.DeepEqual(firstCounts, replayCounts) {
		t.Fatalf("replay = %v/%v, want %v/%v", replayed, replayCounts, first, firstCounts)
	}
	if !reflect.DeepEqual(firstLog.Decisions, replayLog.Decisions) {
		t.Fatalf("replay decisions = %+v, want %+v", replayLog.Decisions, firstLog.Decisions)
	}
}
