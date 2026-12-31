package pbt

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

// Statistic distinguishes the number of trials from total occurrences of an event.
type Statistic = core.Statistic

// TargetBest is the best score observed for one target.
type TargetBest = core.Target

// CoverageResult includes the observed proportion and statistical verdict.
type CoverageResult = core.CoverageResult

// FailureOrigin is the stable identity that shrinking preserves.
type FailureOrigin = core.Origin

// Report holds the engine's final counters. Runs counts exploration, not shrink trials.
type Report[V any] struct {
	Seed             uint64
	Runs, Rejected   int
	Statistics       []Statistic
	Targets          []TargetBest
	Coverage         []CoverageResult
	Warnings, Output []string
	Failure          *Failure[V]
}

// SecondaryFailure is another failing invariant encountered during shrinking.
type SecondaryFailure[V any] struct {
	Origin         FailureOrigin
	Message, Token string
	Counterexample V
}

// Failure contains the final counterexample, if any. Health checks and pinned
// examples need not have replay tokens. Example indexes start at zero.
type Failure[V any] struct {
	TestID, Label, Message                   string
	Seed                                     uint64
	Origin                                   *FailureOrigin
	Example                                  *int
	Counterexample                           *V
	InitialAtoms, MinimalAtoms, ShrinkTrials int
	ShrinkElapsedMS                          uint64
	Token, SavedTo, StatsTable               string
	Secondary                                []SecondaryFailure[V]
	maxChars                                 int
	replayPath                               string
}

func describeFailure[V any](opts runOptions[V], kept []V, f *core.Failure) *Failure[V] {
	result := &Failure[V]{TestID: opts.cfg.TestID, Label: f.Label, Message: f.Message, Seed: f.Seed, Origin: f.Origin, Example: f.Example,
		InitialAtoms: f.InitialAtoms, MinimalAtoms: f.MinimalAtoms, ShrinkTrials: f.ShrinkTrials, ShrinkElapsedMS: f.ShrinkElapsedMS, maxChars: opts.maxValueChars}
	if f.Value != nil {
		v := kept[*f.Value]
		result.Counterexample = &v
	} else if f.Example != nil {
		v := opts.examples[*f.Example]
		result.Counterexample = &v
	}
	if f.Token != nil {
		result.Token = *f.Token
	}
	if f.SavedTo != nil {
		result.SavedTo = *f.SavedTo
	}
	if f.StatsTable != nil {
		result.StatsTable = *f.StatsTable
	}
	for _, s := range f.Secondary {
		result.Secondary = append(result.Secondary, SecondaryFailure[V]{s.Origin, s.Message, s.Token, kept[s.Value]})
	}
	return result
}

// ReplayCommand filters to this test (including each subtest) and disables the
// Go test cache. Run it from the original package. No token means no command.
func (f *Failure[V]) ReplayCommand() string {
	if f.Token == "" {
		return ""
	}
	parts := strings.Split(f.TestID, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	pattern := strings.ReplaceAll(strings.Join(parts, "/"), "'", `'\''`)
	env := "PBT_REPLAY=" + f.Token
	if len(f.Token) > maxInlineToken {
		if f.replayPath == "" {
			return ""
		}
		env = "PBT_REPLAY_FILE='" + strings.ReplaceAll(f.replayPath, "'", `'\''`) + "'"
	}
	return env + " go test -count=1 -run '" + pattern + "'"
}

func counterexampleText(v any, limit int) string {
	s := fmt.Sprintf("%#v", v)
	if limit > 0 && utf8.RuneCountInString(s) > limit {
		return string([]rune(s)[:limit]) + "…"
	}
	return s
}

// Error formats a human-readable failure with its native replay command.
func (f *Failure[V]) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s (seed %d)\n%s", f.TestID, f.Label, f.Seed, f.Message)
	if f.Example != nil {
		fmt.Fprintf(&b, "\nPinned example: %d", *f.Example+1)
	}
	if f.Counterexample != nil {
		fmt.Fprintf(&b, "\nCounterexample: %s", counterexampleText(*f.Counterexample, f.maxChars))
	}
	if f.ShrinkTrials != 0 {
		fmt.Fprintf(&b, "\nShrinking: %d → %d atoms (%d trials)", f.InitialAtoms, f.MinimalAtoms, f.ShrinkTrials)
	}
	if f.StatsTable != "" {
		fmt.Fprintf(&b, "\n%s", f.StatsTable)
	}
	for _, s := range f.Secondary {
		fmt.Fprintf(&b, "\nSecondary failure: %s: %s\n%s", s.Message, counterexampleText(s.Counterexample, f.maxChars), s.Token)
	}
	if f.SavedTo != "" {
		fmt.Fprintf(&b, "\nSaved to: %s", f.SavedTo)
	}
	if cmd := f.ReplayCommand(); cmd != "" {
		fmt.Fprintf(&b, "\nReplay: %s", cmd)
	} else if len(f.Token) > maxInlineToken {
		fmt.Fprintf(&b, "\nReplay token too large for the environment. Save this line to a file and set PBT_REPLAY_FILE to its path:\n%s", f.Token)
	}
	return b.String()
}
