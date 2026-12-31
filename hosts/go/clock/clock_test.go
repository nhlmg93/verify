package clock_test

import (
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nhlmg93/verify/hosts/go/clock"
)

func advance(t *testing.T, c *clock.Clock, target uint64) {
	t.Helper()
	if err := c.AdvanceTo(target); err != nil {
		t.Fatal(err)
	}
	if got := c.NowNS(); got != target {
		t.Fatalf("NowNS() = %d after advancing to %d", got, target)
	}
}

func requireTimer(t *testing.T, c *clock.Clock, want uint64) {
	t.Helper()
	next := c.NextTimerNS()
	if next == nil {
		t.Fatalf("missing timer due at %d ns", want)
	}
	if *next != want {
		t.Fatalf("NextTimerNS() = %d, want %d", *next, want)
	}
}

func TestNextTimerNSDistinguishesZeroFromMissing(t *testing.T) {
	var c clock.Clock
	if c.NextTimerNS() != nil {
		t.Fatal("new clock reported a timer")
	}
	fired := 0
	timer := c.AfterFunc(-time.Second, func() { fired++ })
	requireTimer(t, &c, 0)
	*c.NextTimerNS() = 42 // a reply must not expose mutable queue state
	requireTimer(t, &c, 0)
	if fired != 0 {
		t.Fatal("timer ran before a turn")
	}
	advance(t, &c, 0)
	if fired != 1 || timer.Stop() || c.NextTimerNS() != nil {
		t.Fatal("same-time turn did not consume the timer exactly once")
	}
}

func TestAdvanceToOrdersNestedTimersAndCancellation(t *testing.T) {
	c := clock.New(100)
	type event struct {
		name string
		ns   uint64
	}
	var events []event
	record := func(name string) { events = append(events, event{name, c.NowNS()}) }
	c.AfterFunc(8, func() { record("late") })
	var cancelled *clock.Timer
	c.AfterFunc(3, func() {
		record("first")
		if !cancelled.Stop() || cancelled.Stop() {
			t.Fatal("could not cancel a tied timer exactly once")
		}
		c.AfterFunc(0, func() { record("nested") })
		c.AfterFunc(2, func() { record("follow-up") })
	})
	cancelled = c.AfterFunc(3, func() { record("cancelled") })
	c.AfterFunc(3, func() { record("second") })
	head := c.AfterFunc(1, func() { record("head") })
	requireTimer(t, c, 101)
	if !head.Stop() {
		t.Fatal("failed to stop earliest timer")
	}
	requireTimer(t, c, 103)
	advance(t, c, 102)
	if len(events) != 0 {
		t.Fatalf("timers fired early: %v", events)
	}
	advance(t, c, 107)
	want := []event{{"first", 103}, {"second", 103}, {"nested", 103}, {"follow-up", 105}}
	if !slices.Equal(events, want) {
		t.Fatalf("fired %v, want %v", events, want)
	}
	requireTimer(t, c, 108)
	advance(t, c, 108)
	if !slices.Equal(events, append(want, event{"late", 108})) || c.NextTimerNS() != nil {
		t.Fatalf("wrong final turn: %v", events)
	}
}

func TestAdvanceToRejectsRewindAndSaturatesDeadlines(t *testing.T) {
	c := clock.New(math.MaxUint64 - 2)
	fired := false
	c.AfterFunc(time.Hour, func() { fired = true })
	if err := c.AdvanceTo(0); err == nil || c.NowNS() != math.MaxUint64-2 {
		t.Fatalf("rewind: err = %v, now = %d", err, c.NowNS())
	}
	requireTimer(t, c, math.MaxUint64)
	advance(t, c, math.MaxUint64-1)
	if fired {
		t.Fatal("overflowing deadline fired early")
	}
	advance(t, c, math.MaxUint64)
	if !fired {
		t.Fatal("timer missing at the last representable deadline")
	}
}

func TestAdvanceToBoundsSelfRescheduling(t *testing.T) {
	c := clock.New(7)
	var repeat func()
	var pending *clock.Timer
	calls := 0
	repeat = func() {
		calls++
		if calls > 10_000 {
			t.Fatal("unbounded rescheduling")
		}
		pending = c.AfterFunc(0, repeat)
	}
	c.AfterFunc(1, repeat)
	if err := c.AdvanceTo(9); err == nil || calls != 10_000 || c.NowNS() != 8 {
		t.Fatalf("timer storm: err = %v, callbacks = %d, now = %d", err, calls, c.NowNS())
	}
	requireTimer(t, c, 8)
	if !pending.Stop() || c.NextTimerNS() != nil {
		t.Fatal("could not cancel the remaining timer")
	}
	advance(t, c, 9)
}

func TestAdvanceToRejectsOverlapWhileCallbackRuns(t *testing.T) {
	c := clock.New(0)
	started, resume := make(chan struct{}), make(chan struct{})
	timer := c.AfterFunc(1, func() {
		close(started)
		<-resume
	})
	done := make(chan error, 1)
	go func() { done <- c.AdvanceTo(2) }()
	<-started
	if timer.Stop() || c.NextTimerNS() != nil || c.NowNS() != 1 {
		t.Error("running callback still pending or at wrong time")
	}
	if err := c.AdvanceTo(3); err == nil {
		t.Error("overlapping advance accepted")
	}
	fired := false
	c.AfterFunc(1, func() { fired = true })
	close(resume)
	if err := <-done; err != nil || !fired || c.NowNS() != 2 {
		t.Fatalf("advance: err = %v, fired = %v, now = %d", err, fired, c.NowNS())
	}
}

func TestConcurrentTimerStopOrFire(t *testing.T) {
	c := clock.New(0)
	const n = 256
	var fired [n]int
	var stopped [n]bool
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			timer := c.AfterFunc(0, func() { fired[i]++ })
			c.NextTimerNS()
			c.NowNS()
			stopped[i] = timer.Stop()
		}()
	}
	close(start)
	for ns := range n {
		advance(t, c, uint64(ns))
	}
	wg.Wait()
	for i := range n {
		if (stopped[i] && fired[i] != 0) || (!stopped[i] && fired[i] != 1) {
			t.Fatalf("timer %d: stopped = %v, fired %d times", i, stopped[i], fired[i])
		}
	}
	if c.NextTimerNS() != nil {
		t.Fatal("timer left behind after all timers fired or stopped")
	}
}
