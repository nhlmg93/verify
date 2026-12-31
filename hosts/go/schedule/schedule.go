// Package schedule implements tear's host protocol v4 task scheduling. A host
// presents the runnable tasks at each scheduling point; the scheduler does not
// control the order in which Go runs goroutines.
package schedule

// Kind identifies a seeded scheduling strategy on the wire.
type Kind string

const (
	// Random runs the default task half the time, otherwise a uniform alternative.
	Random Kind = "random"
	// PCT changes priorities at seeded choice points.
	PCT Kind = "pct"
	// MaxPCTDepth bounds the number of change-point draws to 1023 per step.
	MaxPCTDepth = 1024
)

// Schedule directs one stream of a step. Set either Strategy and Seed, or Replay.
// Zero Depth and Points use the scheduler defaults; zero Calls means absent.
// The zero Schedule replays no deviations (default order).
type Schedule struct {
	Strategy Kind
	Seed     uint64
	Depth    uint32
	Points   uint32
	Replay   []ReplayDecision
	Calls    int
}

// ReplayDecision addresses zero-based choice point At unless Among is non-nil.
// Then Pick names a task in the recorded order, at the Nth occurrence of the
// same multiset of names. An omitted Nth means the first occurrence.
type ReplayDecision struct {
	At    uint32
	Pick  uint32
	Among []string
	Nth   uint32
}

// Task identifies one runnable task. An empty Label uses ID for replay.
type Task struct {
	ID, Label string
}

func (t Task) name() string {
	if t.Label != "" {
		return t.Label
	}
	return t.ID
}

// Decision records the chosen index in default order, not in the caller's slice.
type Decision struct {
	Pick     int      `json:"pick"`
	Runnable []string `json:"runnable"`
}

// Log records one request. Single-task scheduling points count only as Forced.
type Log struct {
	Decisions []Decision        `json:"decisions"`
	Labels    map[string]string `json:"labels,omitempty"`
	Forced    uint64            `json:"forced"`
}
