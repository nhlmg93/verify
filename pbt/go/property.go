// Package pbt checks properties of generated Go values with Tear's native
// property-testing engine. Use Check inside an ordinary Go test. A failing
// property is replayed and shrunk before the enclosing test is marked failed.
// Use a separate test or subtest per property, and do not mutate generated
// inputs: their values may be retained as counterexamples.
package pbt

import (
	"fmt"
	"math"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

// T is one trial, not the enclosing testing.T. Use it only from the callback's
// goroutine. Failure and rejection stop the current callback using panic/recover.
type T struct {
	report core.TrialReport
}

// Assume discards an input that does not satisfy a precondition.
func (t *T) Assume(ok bool) {
	if !ok {
		t.stop(core.Rejected, "")
	}
}

// Assert fails this trial if ok is false. Use FailAs for distinct invariants.
func (t *T) Assert(ok bool, message string) {
	if !ok {
		t.FailAs("assertion", message)
	}
}

// Fatalf fails this trial with a formatted diagnostic, not the enclosing test.
func (t *T) Fatalf(format string, args ...any) {
	t.FailAs("assertion", fmt.Sprintf(format, args...))
}

// FailAs names an invariant so shrinking cannot replace it with another one.
// Keep name stable; put the observed values in message instead.
func (t *T) FailAs(name, message string) {
	t.report.Origin = core.Origin{Property: "default", OperatorPath: name, Verdict: "assertionFailed"}
	t.stop(core.Failed, message)
}

func (t *T) stop(outcome core.TrialOutcome, message string) {
	t.report.Outcome = outcome
	t.report.Message = strings.ToValidUTF8(message, "�")
	panic(t)
}

// Collect records a category/tag observation in the statistics table.
func (t *T) Collect(category, tag string) {
	t.report.Events = append(t.report.Events, core.Event{Category: category, Tag: tag})
}

// Cover marks this trial as a hit for a WithCoverage requirement.
func (t *T) Cover(label string, hit bool) {
	if hit {
		t.report.Labels = append(t.report.Labels, label)
	}
}

// Target asks guided search to maximize a finite score for label.
func (t *T) Target(label string, score float64) {
	if math.IsInf(score, 0) || math.IsNaN(score) {
		t.stop(core.Usage, "target score must be finite")
	}
	t.report.Targets = append(t.report.Targets, core.Target{Label: label, Score: score})
}

func (t *T) invoke(property func()) {
	completed := false
	defer func() {
		// GODEBUG=panicnil=1 permits recover() == nil on an actual panic.
		p := recover()
		if !completed && !(p == t && t.report.Outcome != core.Passed) {
			t.report.Outcome = core.Failed
			t.report.Origin = core.Origin{Property: "default", OperatorPath: "defect", Verdict: "defect"}
			t.report.Message = strings.ToValidUTF8(fmt.Sprintf("panic: %v\n%s", p, debug.Stack()), "�")
		}
	}()
	property()
	completed = true
}

// Check runs a named property with the identity of the enclosing Go test.
// Call methods on the trial T, not testing.T, inside the property.
func Check[V any](t testing.TB, gen Gen[V], property func(*T, V), options ...RunOption) {
	t.Helper()
	pkg := testPackage()
	opts := append([]RunOption{func(s *runSettings) { s.cfg.TestFile = &pkg }}, options...)
	r, err := Run(t.Name(), gen, property, opts...)
	if other, ok := err.(otherTestLevel); ok {
		if strings.HasPrefix(other.name, t.Name()+"/") {
			t.Cleanup(func() {
				if owner, ok := replayOwners.Load(other.token); !ok || owner != other.name {
					t.Errorf("pbt: replay target %q did not run; check subtest names", other.name)
				}
			})
		}
		// Testing runs the parent too when -run selects a nested property.
		// Do not call Skip: the requested child may not have run yet.
		t.Log("pbt: replay belongs to another level of this test")
		return
	}
	if err != nil {
		t.Fatal(err)
		return
	}
	for _, line := range r.Output {
		t.Log(line)
	}
	for _, line := range r.Warnings {
		t.Logf("pbt warning: %s", line)
	}
	if r.Failure != nil {
		t.Fatal(r.Failure)
	}
}

// Run returns a completed report, including property, health and usage failures
// in Report.Failure. A non-nil error means the run itself could not complete.
func Run[V any](testID string, gen Gen[V], property func(*T, V), options ...RunOption) (Report[V], error) {
	var out Report[V]
	if gen.draw == nil || property == nil {
		return out, fmt.Errorf("pbt: Run requires a generator and property")
	}
	opts, err := resolveOptions[V](testID, options)
	if err != nil {
		return out, err
	}
	run, err := core.NewRun(opts.cfg)
	if err != nil {
		return out, err
	}
	defer run.Close()
	store := newFailureStore(opts.failureDir, testID)
	var kept []V
	start := time.Now()
	for {
		need, err := run.Next()
		if err != nil {
			return out, err
		}
		switch n := need.(type) {
		case core.Example, core.Explore, core.Replay:
			trial := &T{}
			trial.report.StartedMS = uint64(time.Since(start).Milliseconds())
			value, source, drawErr := drawTrial(gen, n, opts.examples)
			if drawErr == nil {
				trial.invoke(func() { property(trial, value) })
				if trial.report.Outcome == core.Failed {
					trial.report.Value = uint32(len(kept))
					kept = append(kept, value)
				}
			} else if drawErr == errFiltered {
				trial.report.Outcome = core.Filtered
			} else if drawErr == errTooLarge {
				trial.report.Outcome = core.TooLarge
			} else {
				return out, drawErr
			}
			if source != nil {
				trial.report.Labels = append(trial.report.Labels, source.labels...)
				if source.mode != exploreMode || trial.report.Outcome != core.Passed || len(trial.report.Targets) != 0 {
					trial.report.Words, trial.report.Spans = source.tape()
				}
			}
			trial.report.EndedMS = uint64(time.Since(start).Milliseconds())
			err = run.ReportTrial(trial.report)
		case core.LoadFailures:
			entries, e := store.load()
			if e != nil {
				out.Warnings = append(out.Warnings, e.Error())
				entries = nil
			}
			err = run.ReportFailures(entries)
		case core.SaveFailures:
			path, e := store.save(n.Entries)
			if e != nil {
				out.Warnings = append(out.Warnings, e.Error())
				path = nil
			}
			err = run.ReportSaved(path)
		case core.Timestamp:
			err = run.ReportTimestamp(time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
		case core.Warn:
			out.Warnings = append(out.Warnings, n.Text)
			err = run.ReportDone()
		case core.Print:
			out.Output = append(out.Output, n.Text)
			err = run.ReportDone()
		case core.Result:
			out.Seed, out.Runs, out.Rejected = n.Seed, n.Runs, n.Rejected
			out.Statistics, out.Targets, out.Coverage = n.Statistics, n.Targets, n.Coverage
			if n.Failure != nil {
				out.Failure = describeFailure(opts, kept, n.Failure)
				if err := out.Failure.prepareReplay(store.path); err != nil {
					out.Warnings = append(out.Warnings, err.Error())
				}
			}
			return out, nil
		default:
			return out, fmt.Errorf("pbt: unknown native request %T", need)
		}
		if err != nil {
			return out, err
		}
	}
}

// Generator errors are not counterexamples: no property ran on that input.
func drawTrial[V any](gen Gen[V], need core.Need, examples []V) (value V, source *Source, err error) {
	completed := false
	defer func() {
		if p := recover(); !completed {
			switch p {
			case errFiltered:
				err = errFiltered
			case errTooLarge:
				err = errTooLarge
			default:
				err = fmt.Errorf("pbt: generator panic: %v\n%s", p, debug.Stack())
			}
		}
	}()
	switch n := need.(type) {
	case core.Example:
		value = examples[n.Index]
		completed = true
		return value, nil, nil
	case core.Explore:
		source = exploreSource(n.Words, n.Next)
	case core.Replay:
		source = replaySource(n.Words, n.Fallback)
	}
	value = gen.Draw(source)
	completed = true
	return value, source, nil
}
