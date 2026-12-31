// Package host runs Go models against real application code under Tear's v4
// runner. Build a Go executable that calls Serve and run tear test --host PATH.
// The engine picks actions, shrinks failures and records decisions. Go owns
// the application, state and assertions. Only explicitly exposed scheduling
// points and timers are controlled, not arbitrary goroutines or time.Sleep.
package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/nhlmg93/verify/hosts/go/clock"
	"github.com/nhlmg93/verify/hosts/go/gen"
	"github.com/nhlmg93/verify/hosts/go/internal/wire"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

// Test describes a local model. Open must create fresh app and model state on
// every trial, including replay and shrink attempts. Hosts are local app names.
type Test struct {
	ID           string                         `json:"id"`
	Description  string                         `json:"description,omitempty"`
	MaxSteps     uint32                         `json:"maxSteps,omitempty"`
	Bug          string                         `json:"bug,omitempty"`
	Services     []string                       `json:"services,omitempty"`
	Hosts        []string                       `json:"hosts"`
	Concurrency  uint32                         `json:"concurrency,omitempty"`
	AllowPending bool                           `json:"allowPending,omitempty"`
	Processes    uint32                         `json:"processes,omitempty"`
	Cover        []Coverage                     `json:"cover,omitempty"`
	Open         func(*Context) (*Trial, error) `json:"-"`
}

// Coverage requires a tag in a fraction of passing trials. Zero means at least one hit.
type Coverage struct {
	Label      string  `json:"label"`
	MinPercent float64 `json:"minPercent"`
}

func describe(tests []Test) (json.RawMessage, error) {
	if len(tests) == 0 {
		return nil, errors.New("host: no tests registered")
	}
	for i, test := range tests {
		if test.ID == "" || test.Open == nil || len(test.Hosts) == 0 {
			return nil, fmt.Errorf("host: test %d needs ID, Hosts and Open", i)
		}
		if test.Concurrency == 1 {
			return nil, fmt.Errorf("host: concurrency for %q must be zero or at least two", test.ID)
		}
		for _, prior := range tests[:i] {
			if prior.ID == test.ID {
				return nil, fmt.Errorf("host: duplicate test %q", test.ID)
			}
		}
		for _, names := range [][]string{test.Hosts, test.Services} {
			for j, name := range names {
				if name == "" || slices.Contains(names[:j], name) {
					return nil, fmt.Errorf("host: empty or duplicate name %q for %q", name, test.ID)
				}
			}
		}
		seen := map[string]bool{}
		for _, c := range test.Cover {
			if len(c.Label) == 0 || len(c.Label) > 1024 || seen[c.Label] || math.IsNaN(c.MinPercent) || c.MinPercent < 0 || c.MinPercent > 100 {
				return nil, fmt.Errorf("host: invalid or duplicate coverage requirement %q", c.Label)
			}
			seen[c.Label] = true
		}
	}
	return wire.Marshal(map[string]any{"tests": tests})
}

// Context belongs to one trial. Its clock uses the runner's Unix epoch in
// nanoseconds. Bug is empty for the fixed app. Treat URLs as read-only.
type Context struct {
	Seed                          uint64
	Bug                           string
	URLs                          map[string]string
	DataDir, SharedDir, RecordDir string
	Restart                       bool
	Clock                         *clock.Clock
	Scheduler                     *schedule.Scheduler
}

// NewRNG returns an independent deterministic stream starting at this trial's
// seed. Call it once during Open, then keep the stream in your application.
func (c *Context) NewRNG() *schedule.SplitMix64 {
	rng := schedule.SplitMix64(c.Seed)
	return &rng
}

// Trial is the local model's lifecycle. State returns optional JSON for the
// viewer. Choices should have a stable order. Act queues sends, Reply receives
// their results after settling, and Check verifies initial and subsequent state.
// Use closures for typed model state shared by these callbacks.
type Trial struct {
	Apps    map[string]App
	State   func() any
	Choices func(*World) ([]Choice, error)
	Act     func(*World, json.RawMessage) error
	Reply   func(*World, Sent, json.RawMessage) error
	Check   func(*World) error
	Close   func() error
}

// App adapts one live application. Only Handle is required. Round handles
// overlapping requests and returns one result per input in original order;
// without it, sends execute serially. Settle waits for pending work and Observe
// reads a snapshot. NextTimerNS exposes any separate application clock.
type App struct {
	Handle      func(json.RawMessage) (any, error)
	Round       func([]json.RawMessage) ([]any, error)
	Settle      func() error
	Observe     func() any
	NextTimerNS func() *uint64
	Close       func() error
}

// Handle adapts a typed application method to App.Handle.
func Handle[A, R any](f func(A) (R, error)) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		a, err := Decode[A](raw)
		if err != nil {
			return nil, err
		}
		return f(a)
	}
}

// Act decodes the selected action into a Go type before invoking the model.
func Act[A any](f func(*World, A) error) func(*World, json.RawMessage) error {
	return func(w *World, raw json.RawMessage) error {
		a, err := Decode[A](raw)
		if err != nil {
			return err
		}
		return f(w, a)
	}
}

// Reply decodes one app reply; sent identifies the originating request.
func Reply[R any](f func(*World, Sent, R) error) func(*World, Sent, json.RawMessage) error {
	return func(w *World, s Sent, raw json.RawMessage) error {
		v, err := Decode[R](raw)
		if err != nil {
			return err
		}
		return f(w, s, v)
	}
}

// Decode reads a typed action, response, snapshot or stand-in request body.
func Decode[V any](raw json.RawMessage) (V, error) {
	var value V
	err := json.Unmarshal(raw, &value)
	if err != nil {
		return value, fmt.Errorf("host: decode %T: %w", value, err)
	}
	return value, nil
}

// Choice offers an exact or generated action. Use Exact or Generated.
type Choice struct {
	weight uint32
	name   string
	gen    *gen.Descriptor
	action any
}

// Exact offers a fixed JSON value, with weight one.
func Exact(action any) Choice { return Choice{action: action, weight: 1} }

// Generated asks Tear to draw and shrink the arguments of a named action.
func Generated(name string, g gen.Descriptor) Choice { return Choice{name: name, gen: &g, weight: 1} }

// Weight changes the relative likelihood of a choice. Weight must be positive.
func (c Choice) Weight(weight uint32) Choice { c.weight = weight; return c }

// MarshalJSON encodes the model action for the v4 runner.
func (c Choice) MarshalJSON() ([]byte, error) {
	if c.weight == 0 {
		return nil, errors.New("host: choice weight must be positive")
	}
	if c.gen == nil {
		return wire.Marshal(map[string]any{"weight": c.weight, "action": c.action})
	}
	if c.name == "" {
		return nil, errors.New("host: generated choice needs a name")
	}
	return wire.Marshal(map[string]any{"weight": c.weight, "name": c.name, "gen": c.gen})
}
