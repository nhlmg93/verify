package schedule

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Options supplies PCT defaults when the wire schedule omits them. Zero values
// select depth 2 and 8 expected choice points.
type Options struct {
	PCTDepth          uint32
	PCTExpectedPoints uint32
}

// Scheduler decides one task at a time. Its zero value uses default order.
// Methods are safe for concurrent use; do not copy a Scheduler after first use.
type Scheduler struct {
	mu       sync.Mutex
	opts     Options
	step     stepState
	revision uint64
}

type stepState struct {
	kind    Kind
	calls   int
	rng     SplitMix64
	changes map[uint64]bool
	point   uint64
	replay  *replayIndex
	// A larger rank is a more recent demotion. Zero ranks run first.
	rank     map[string]uint64
	lastRank uint64
	log      Log
}

// New creates a scheduler with custom PCT defaults.
func New(opts Options) *Scheduler {
	return &Scheduler{opts: opts}
}

// Begin starts a new step, discarding all decisions and demotions. Nil selects
// the default order. The caller may reuse the schedule once Begin returns.
func (s *Scheduler) Begin(schedule *Schedule) {
	s.start(schedule, false)
}

// Continue starts another request of this step with a fresh log. It keeps
// demotions and, for the same strategy, the PRNG and pending change points.
// Replay addresses, by contrast, are relative to the new request.
func (s *Scheduler) Continue(schedule *Schedule) {
	s.start(schedule, true)
}

func (s *Scheduler) start(schedule *Schedule, continuation bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	if schedule == nil {
		schedule = &Schedule{}
	}
	if continuation && schedule.Strategy != "" && schedule.Strategy == s.step.kind {
		s.step.calls = schedule.Calls
		s.step.log = Log{}
		return
	}
	step := stepState{kind: schedule.Strategy, calls: schedule.Calls, rng: SplitMix64(schedule.Seed)}
	if continuation {
		step.rank, step.lastRank = s.step.rank, s.step.lastRank
	}
	if step.kind == PCT {
		depth := cmp.Or(schedule.Depth, s.opts.PCTDepth, 2)
		points := cmp.Or(schedule.Points, s.opts.PCTExpectedPoints, 8)
		step.changes = make(map[uint64]bool)
		for i := uint32(1); i < min(depth, MaxPCTDepth); i++ {
			step.changes[step.rng.below(uint64(points))] = true
		}
	} else if step.kind == "" && len(schedule.Replay) != 0 {
		step.replay = indexReplay(schedule.Replay)
	}
	s.step = step
}

// Revision counts starts, continuations and picks, even when the log is reset.
func (s *Scheduler) Revision() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revision
}

// ExpectedCalls returns the announced round size, or one for a single call.
func (s *Scheduler) ExpectedCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return max(s.step.calls, 1)
}

// Pick returns an index in runnable, leaving the caller's slice unchanged.
// It panics if there are no tasks. A forced pick consumes no strategy draws.
func (s *Scheduler) Pick(runnable []Task) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	step := &s.step
	switch len(runnable) {
	case 0:
		panic("schedule: Pick needs a runnable task")
	case 1:
		step.log.Forced++
		return 0
	}
	ordered := step.order(runnable)
	pick := step.choose(ordered)
	step.point++
	if pick != 0 {
		// The skipped leader goes to the back, even if already demoted.
		if step.rank == nil {
			step.rank = make(map[string]uint64)
		}
		step.lastRank++
		step.rank[ordered[0].ID] = step.lastRank
	}
	ids := make([]string, len(ordered))
	for i, task := range ordered {
		ids[i] = task.ID
		if task.Label != "" {
			if step.log.Labels == nil {
				step.log.Labels = make(map[string]string)
			}
			step.log.Labels[task.ID] = task.Label
		}
	}
	step.log.Decisions = append(step.log.Decisions, Decision{Pick: pick, Runnable: ids})
	return ordered[pick].index
}

func (step *stepState) choose(ordered []orderedTask) int {
	if step.replay != nil {
		return step.replay.pick(step.point, ordered)
	}
	// The protocol's random coin uses the low 53 bits, not the high bit.
	if step.changes[step.point] || (step.kind == Random && step.rng.below(1<<53) >= 1<<52) {
		return 1 + int(step.rng.below(uint64(len(ordered)-1)))
	}
	return 0
}

// Log returns a deep snapshot of decisions, labels and forced picks since the
// last Begin or Continue.
func (s *Scheduler) Log() Log {
	s.mu.Lock()
	defer s.mu.Unlock()
	log := s.step.log
	log.Labels = maps.Clone(log.Labels)
	log.Decisions = slices.Clone(log.Decisions)
	for i, d := range log.Decisions {
		log.Decisions[i].Runnable = slices.Clone(d.Runnable)
	}
	return log
}

// Progress reports the decision and forced counts without copying the log.
func (s *Scheduler) Progress() (decisions int, forced uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.step.log.Decisions), s.step.log.Forced
}

// Order returns a copy in current default order, without recording a decision.
func (s *Scheduler) Order(runnable []Task) []Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Task, len(runnable))
	for i, task := range s.step.order(runnable) {
		out[i] = task.Task
	}
	return out
}

type orderedTask struct {
	Task
	index   int
	rank    uint64
	numeric bool
	digits  string
}

func (step *stepState) order(runnable []Task) []orderedTask {
	ordered := make([]orderedTask, len(runnable))
	for i, task := range runnable {
		t := orderedTask{Task: task, index: i, rank: step.rank[task.ID]}
		t.numeric = task.ID != "" && strings.TrimLeft(task.ID, "0123456789") == ""
		if t.numeric {
			t.digits = strings.TrimLeft(task.ID, "0")
		}
		ordered[i] = t
	}
	slices.SortStableFunc(ordered, compareTasks)
	return ordered
}

// Numeric IDs sort by value without a machine-word limit, then by raw length
// ("0" before "00"). Other IDs follow in UTF-8 byte order.
func compareTasks(a, b orderedTask) int {
	if a.rank != b.rank {
		return cmp.Compare(a.rank, b.rank)
	}
	if a.numeric != b.numeric {
		if a.numeric {
			return -1
		}
		return 1
	}
	if !a.numeric {
		return strings.Compare(a.ID, b.ID)
	}
	if len(a.digits) != len(b.digits) {
		return cmp.Compare(len(a.digits), len(b.digits))
	}
	if a.digits != b.digits {
		return strings.Compare(a.digits, b.digits)
	}
	return cmp.Compare(len(a.ID), len(b.ID))
}

// SplitMix64 is the host's deterministic math/rand/v2.Source. Initialize it
// from the trial seed and keep that stream separate from scheduler choices.
type SplitMix64 uint64

// Uint64 advances one word, matching Swift HostRNG.
func (r *SplitMix64) Uint64() uint64 {
	*r += 0x9e3779b97f4a7c15
	z := uint64(*r)
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// Use the same rejection sampling as crates/tear-protocol/src/step.rs.
func (r *SplitMix64) below(width uint64) uint64 {
	if width <= 1 {
		return 0
	}
	threshold := -width % width
	for {
		z := r.Uint64()
		if z >= threshold {
			return z % width
		}
	}
}
