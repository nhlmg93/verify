// Package core drives tear-pbt-ffi ABI v2. The engine chooses trials;
// Go owns the arguments, callbacks, clock and failure database I/O.
package core

import (
	"errors"
	"fmt"
	"sync"
)

// Profile carries explicit limits; nil disables a time limit. Zero counts are literal.
type Profile struct {
	Name                     string
	MaxRuns                  int
	TargetSteps              int
	MaxShrinkTrials          int
	MaxShrinkStalls          int
	SlowCaseMS               *uint64
	TotalGenerationTimeoutMS *uint64
}

// HealthCheck codes follow HEALTH_CHECKS in tear-pbt-ffi/src/property.rs.
type HealthCheck uint8

// Only these three health checks can be suppressed.
const (
	FilterTooMuch HealthCheck = iota
	DataTooLarge
	TooSlow
)

// CoverageRequirement uses 0 to require at least one hit.
type CoverageRequirement struct {
	Label      string
	MinPercent float64
}

// RunConfig is the complete configuration after the runner resolves defaults.
type RunConfig struct {
	TestID     string
	TestFile   *string
	Profile    Profile
	Seed       uint64
	Replay     *string
	Examples   []bool // true for each expected failure, in declaration order
	Coverage   []CoverageRequirement
	Suppressed []HealthCheck
	ShowStats  bool
}

// Origin identifies failures that the shrinker must keep distinct.
type Origin struct {
	Property     string `json:"property"`
	OperatorPath string `json:"operatorPath"`
	Verdict      string `json:"verdict"`
}

// FailureEntry is one saved failure. The ABI implies database version 1.
type FailureEntry struct {
	TestID     string
	Origin     Origin
	Token      string
	Flaky      bool
	RecordedAt string
}

// Need is one request to the runner, or the final Result. Switch on values, not pointers.
type Need interface{ replyMethod() string }

// Example asks for the pinned argument at a zero-based index.
type Example struct{ Index int }

// Explore starts with Words; refill with Fill(Next, n).
type Explore struct {
	Seed  uint64
	Words []uint64
	Next  uint64
}

// Replay supplies atom triples. When exhausted, draw from Fallback if present,
// otherwise use each draw's simplest value.
type Replay struct {
	Words    []uint64
	Fallback *uint64
}

// LoadFailures requests the current database contents, including on a merge.
type LoadFailures struct{}

// SaveFailures replaces the database contents with Entries.
type SaveFailures struct{ Entries []FailureEntry }

// Timestamp requests an ISO-8601 UTC timestamp.
type Timestamp struct{}

// Warn requests a warning, acknowledged with ReportDone.
type Warn struct{ Text string }

// Print requests ordinary output, acknowledged with ReportDone.
type Print struct{ Text string }

// Span marks a half-open range of atoms, not words.
type Span struct {
	Kind       uint8
	Start, End uint32
}

// TrialOutcome is the ABI verdict for one attempt, including incomplete draws.
type TrialOutcome uint8

// Usage requires Message; Failed requires Origin, Message and Value.
const (
	Passed TrialOutcome = iota
	Rejected
	Usage
	Failed
	Filtered
	TooLarge
)

// Event is a category/tag observation for statistics.
type Event struct{ Category, Tag string }

// Target is a score to maximize, or a label's best score in Result.
type Target struct {
	Label string
	Score float64
}

// TrialReport returns the effective tape actually drawn, not the proposed one.
type TrialReport struct {
	Outcome            TrialOutcome
	Origin             Origin
	Message            string
	Value              uint32   // handle to the runner's retained Go arguments
	Words              []uint64 // (value, width, shrink-toward) triples
	Spans              []Span
	Labels             []string
	Events             []Event
	Targets            []Target
	StartedMS, EndedMS uint64
}

// Statistic counts trials with an event and total occurrences separately.
type Statistic struct {
	Category, Tag string
	Runs, Hits    int
}

// CoverageResult reports the percentage of valid trials that hit Label.
type CoverageResult struct {
	Label      string
	MinPercent float64
	Runs       int
	Percent    float64
	Status     string // met, insufficient or undecided
}

// FailureKind distinguishes a property failure from a health or usage error.
type FailureKind uint8

// Failure.Label names the specific verdict or health check.
const (
	PropertyFailure FailureKind = iota
	HealthFailure
	UsageFailure
)

// SecondaryFailure is another origin discovered while shrinking.
type SecondaryFailure struct {
	Origin  Origin
	Message string
	Value   uint32
	Token   string
}

// Failure contains the minimal argument handle and all replay/report metadata.
type Failure struct {
	Kind                FailureKind
	Example             *int
	Label, Message      string
	Seed                uint64
	Origin              *Origin
	Value               *uint32
	InitialAtoms        int
	MinimalAtoms        int
	ShrinkTrials        int
	ShrinkElapsedMS     uint64
	Token               *string
	Secondary           []SecondaryFailure
	SavedTo, StatsTable *string
}

// Result terminates a run. Failure is nil on success.
type Result struct {
	Seed           uint64
	Runs, Rejected int
	Statistics     []Statistic
	Targets        []Target
	Coverage       []CoverageResult
	Failure        *Failure
}

// The ABI does not tag replies. Check the expected method before sending
// bytes: otherwise a wrong reply could parse as a valid answer.
const (
	trialReply = "ReportTrial"
	loadReply  = "ReportFailures"
	saveReply  = "ReportSaved"
	timeReply  = "ReportTimestamp"
	doneReply  = "ReportDone"
)

func (Example) replyMethod() string      { return trialReply }
func (Explore) replyMethod() string      { return trialReply }
func (Replay) replyMethod() string       { return trialReply }
func (LoadFailures) replyMethod() string { return loadReply }
func (SaveFailures) replyMethod() string { return saveReply }
func (Timestamp) replyMethod() string    { return timeReply }
func (Warn) replyMethod() string         { return doneReply }
func (Print) replyMethod() string        { return doneReply }
func (Result) replyMethod() string       { return "" }

// Run owns one native PropertyRun. Do not copy. Calls may move between goroutines.
type Run struct {
	mu      sync.Mutex
	handle  uint32
	waiting string
}

// NewRun starts a property run. Defer Close to release it even on early exit.
func NewRun(cfg RunConfig) (*Run, error) {
	handle, err := newHandle(encodeConfig(cfg))
	if err != nil {
		return nil, err
	}
	return &Run{handle: handle}, nil
}

// Close releases a finished or abandoned run. Repeated calls are harmless.
func (r *Run) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.free()
}

func (r *Run) free() {
	if r.handle != 0 {
		freeHandle(r.handle)
		r.handle = 0
	}
}

var errClosed = errors.New("tear-pbt: run is closed")

// Next returns one need. Answer it before advancing again. Result closes the run.
func (r *Run) Next() (Need, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handle == 0 {
		return nil, errClosed
	}
	if r.waiting != "" {
		return nil, fmt.Errorf("tear-pbt: call %s before calling Next again", r.waiting)
	}
	tag, out, err := nextNeed(r.handle)
	if err != nil {
		r.free()
		return nil, err
	}
	need, err := decodeNeed(tag, out)
	if err != nil {
		r.free()
		return nil, err
	}
	r.waiting = need.replyMethod()
	if r.waiting == "" {
		r.free()
	}
	return need, nil
}

// ReportTrial answers Example, Explore or Replay.
func (r *Run) ReportTrial(t TrialReport) error {
	return r.report(trialReply, t.Words, encodeTrial(t))
}

// ReportFailures answers LoadFailures: nil disables storage, an empty non-nil slice enables it.
func (r *Run) ReportFailures(entries []FailureEntry) error {
	var w encoder
	w.flag(entries != nil)
	if entries != nil {
		w.count(len(entries))
		for _, e := range entries {
			w.str(e.TestID)
			w.origin(e.Origin)
			w.str(e.Token)
			w.flag(e.Flaky)
			w.str(e.RecordedAt)
		}
	}
	return r.report(loadReply, nil, w)
}

// ReportSaved answers SaveFailures with the path, or nil if not saved.
func (r *Run) ReportSaved(path *string) error {
	var w encoder
	w.optStr(path)
	return r.report(saveReply, nil, w)
}

// ReportTimestamp answers Timestamp with a UTC ISO-8601 timestamp.
func (r *Run) ReportTimestamp(iso string) error {
	var w encoder
	w.str(iso)
	return r.report(timeReply, nil, w)
}

// ReportDone acknowledges Warn or Print.
func (r *Run) ReportDone() error { return r.report(doneReply, nil, encoder{}) }

func (r *Run) report(method string, words []uint64, w encoder) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handle == 0 {
		return errClosed
	}
	if r.waiting == "" {
		return errors.New("tear-pbt: call Next before reporting a reply")
	}
	if r.waiting != method {
		return fmt.Errorf("tear-pbt: expected %s, got %s", r.waiting, method)
	}
	if err := reportNeed(r.handle, words, w); err != nil {
		return err
	}
	r.waiting = ""
	return nil
}
