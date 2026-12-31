package core

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func startRun(t *testing.T, cfg RunConfig) *Run {
	t.Helper()
	r, err := NewRun(cfg)
	check(t, err)
	t.Cleanup(r.Close)
	return r
}

func nextAs[T Need](t *testing.T, r *Run) T {
	t.Helper()
	n, err := r.Next()
	check(t, err)
	v, ok := n.(T)
	if !ok {
		t.Fatalf("expected %T, got %T %+v", v, n, n)
	}
	return v
}

func TestInvalidRunConfig(t *testing.T) {
	for _, cfg := range []RunConfig{
		{TestID: "\xff"},
		{Profile: Profile{MaxRuns: -1}},
		{Profile: Profile{MaxShrinkTrials: math.MaxUint32 + 1}},
		{Coverage: []CoverageRequirement{{"bad", math.NaN()}}},
		{Suppressed: []HealthCheck{3}},
	} {
		if r, err := NewRun(cfg); err == nil {
			r.Close()
			t.Errorf("invalid config accepted: %+v", cfg)
		}
	}
}

func TestReportRetryAndClose(t *testing.T) {
	r := startRun(t, RunConfig{Profile: Profile{MaxRuns: 1}})
	if r.ReportDone() == nil {
		t.Fatal("report before Next")
	}
	nextAs[LoadFailures](t, r)
	if _, err := r.Next(); err == nil {
		t.Fatal("skipped pending need")
	}
	if r.ReportTrial(TrialReport{}) == nil {
		t.Fatal("wrong reply accepted")
	}
	check(t, r.ReportFailures(nil))
	nextAs[Explore](t, r)
	if err := r.ReportTrial(TrialReport{Words: []uint64{8, 8, 0}}); err == nil || !strings.Contains(err.Error(), "invalid atom") {
		t.Fatalf("expected native error, got %v", err)
	}
	check(t, r.ReportTrial(TrialReport{}))
	if res := nextAs[Result](t, r); res.Runs != 1 || res.Failure != nil {
		t.Fatalf("%+v", res)
	}
	if _, err := r.Next(); !errors.Is(err, errClosed) {
		t.Fatal(err)
	}
	r.Close()

	abandoned := startRun(t, RunConfig{})
	nextAs[LoadFailures](t, abandoned)
	abandoned.Close()
	if err := abandoned.ReportFailures(nil); !errors.Is(err, errClosed) {
		t.Fatal(err)
	}
}

func TestExampleAndUsageFailure(t *testing.T) {
	for _, tc := range []struct {
		outcome TrialOutcome
		kind    FailureKind
	}{
		{Passed, HealthFailure}, {Usage, UsageFailure}, {Failed, PropertyFailure},
	} {
		r := startRun(t, RunConfig{Examples: []bool{false, tc.outcome != Failed}})
		if nextAs[Example](t, r).Index != 0 {
			t.Fatal("first index")
		}
		check(t, r.ReportTrial(TrialReport{}))
		if nextAs[Example](t, r).Index != 1 {
			t.Fatal("second index")
		}
		check(t, r.ReportTrial(TrialReport{Outcome: tc.outcome, Message: "bad example"}))
		f := nextAs[Result](t, r).Failure
		if f == nil || f.Kind != tc.kind || f.Token != nil ||
			tc.outcome == Usage && (f.Example != nil || f.Message != "bad example") ||
			tc.outcome != Usage && (f.Example == nil || *f.Example != 1) {
			t.Fatalf("bad example failure: %+v", f)
		}
	}
}

func TestCoverageStatisticsAndTargeting(t *testing.T) {
	slow, budget := uint64(5), uint64(1000)
	r := startRun(t, RunConfig{
		TestID: "counts", Seed: 7, ShowStats: true,
		Profile:  Profile{Name: "pr", MaxRuns: 2, TargetSteps: 10, SlowCaseMS: &slow, TotalGenerationTimeoutMS: &budget},
		Coverage: []CoverageRequirement{{"hit", 0}}, Suppressed: []HealthCheck{DataTooLarge},
	})
	nextAs[LoadFailures](t, r)
	check(t, r.ReportFailures(nil))
	for _, outcome := range []TrialOutcome{Rejected, Filtered, TooLarge} {
		nextAs[Explore](t, r)
		check(t, r.ReportTrial(TrialReport{Outcome: outcome}))
	}
	report := TrialReport{
		Words: []uint64{42, 100, 0}, Labels: []string{"hit"}, Events: []Event{{"size", "big"}, {"size", "big"}},
		Targets: []Target{{"score", 23.25}}, StartedMS: 1, EndedMS: 7,
	}
	nextAs[Explore](t, r)
	check(t, r.ReportTrial(report))
	if warn := nextAs[Warn](t, r); !strings.Contains(warn.Text, "slow trial") {
		t.Fatal(warn.Text)
	}
	check(t, r.ReportDone())
	nextAs[Explore](t, r)
	report.StartedMS = 7
	check(t, r.ReportTrial(report))
	targeted, printed := false, false
	for {
		need, err := r.Next()
		check(t, err)
		switch n := need.(type) {
		case Replay:
			if n.Fallback == nil {
				t.Fatal("missing mutation fallback")
			}
			targeted = true
			check(t, r.ReportTrial(TrialReport{Outcome: Rejected}))
		case Print:
			printed = strings.Contains(n.Text, "size")
			check(t, r.ReportDone())
		case Result:
			if !targeted || !printed || n.Failure != nil || n.Runs != 2 || n.Rejected != 3 ||
				!slices.Equal(n.Coverage, []CoverageResult{{"hit", 0, 2, 100, "met"}}) ||
				!slices.Equal(n.Targets, report.Targets) ||
				!slices.Contains(n.Statistics, Statistic{"size", "big", 2, 4}) {
				t.Fatalf("targeted=%v printed=%v: %+v", targeted, printed, n)
			}
			return
		default:
			t.Fatalf("unexpected need %T", n)
		}
	}
}

func TestSecondaryFailureAndEmptyStore(t *testing.T) {
	cfg := RunConfig{
		TestID: "two origins", Seed: 42,
		Profile: Profile{MaxRuns: 2, MaxShrinkTrials: 1000, MaxShrinkStalls: 100},
	}
	r := startRun(t, cfg)
	nextAs[LoadFailures](t, r)
	check(t, r.ReportFailures([]FailureEntry{}))
	nextAs[Explore](t, r)
	check(t, r.ReportTrial(TrialReport{Labels: []string{"before"}}))
	nextAs[Explore](t, r)
	// Every value fails, but values below 500 are a distinct defect.
	report := func(x uint64) {
		op := "big"
		if x < 500 {
			op = "small"
		}
		check(t, r.ReportTrial(TrialReport{
			Outcome: Failed, Origin: Origin{"default", op, "assertionFailed"},
			Message: fmt.Sprintf("%s:%d", op, x), Value: uint32(x), Words: []uint64{x, 1001, 0},
		}))
	}
	report(750)
	var saved []FailureEntry
	for {
		need, err := r.Next()
		check(t, err)
		switch n := need.(type) {
		case Replay:
			var x uint64
			if len(n.Words) > 0 {
				x = n.Words[0]
			}
			report(x)
		case Timestamp:
			check(t, r.ReportTimestamp("2026-12-31T00:00:00Z"))
		case LoadFailures:
			check(t, r.ReportFailures([]FailureEntry{}))
		case SaveFailures:
			saved = n.Entries
			check(t, r.ReportSaved(nil))
		case Result:
			f := n.Failure
			if f == nil || f.Message != "big:500" || f.SavedTo != nil || f.StatsTable == nil ||
				!strings.Contains(*f.StatsTable, "before") || len(f.Secondary) != 1 || len(saved) != 2 {
				t.Fatalf("failure=%+v saved=%+v", f, saved)
			}
			other := f.Secondary[0]
			if other.Origin.OperatorPath != "small" || other.Value != 0 || other.Message != "small:0" ||
				other.Token == "" || other.Token != saved[1].Token {
				t.Fatalf("secondary=%+v saved=%+v", other, saved)
			}
			return
		default:
			t.Fatalf("unexpected need %T", n)
		}
	}
}

// loop_02_failing_saved_entry_is_shrunk_and_replaced in pbt/spec/fixtures/loop/cases.json.
// Exercise a planted threshold bug, then explicit replay and pruning after the fix.
func TestSavedFailureShrinkReplayAndPrune(t *testing.T) {
	const id = "loop_02_failing_saved_entry_is_shrunk_and_replaced"
	const saved = "tpbt2_VFBCVAIAAAAAAAAAAAMBAAH0A-kHAAAkDK43"
	const minimal = "tpbt2_VFBCVAIAAAAAAAAAAAMBAgEybG9vcF8wMl9mYWlsaW5nX3NhdmVkX2VudHJ5X2lzX3NocnVua19hbmRfcmVwbGFjZWQDEJmBWtsoUy5c_lzic87Fv6IBKukHAAEAAAGQZLFu"
	const now = "2026-12-31T00:00:00Z"
	origin := Origin{"default", "assertion", "assertionFailed"}
	db := []FailureEntry{{id, origin, saved, true, ""}}
	path := id + ".jsonl"
	cfg := RunConfig{TestID: id, Seed: 1, Profile: Profile{Name: "pr", MaxRuns: 100, MaxShrinkTrials: 1000, MaxShrinkStalls: 100}}
	drive := func(fixed bool) Result {
		r := startRun(t, cfg)
		for {
			need, err := r.Next()
			check(t, err)
			switch n := need.(type) {
			case LoadFailures:
				err = r.ReportFailures(db)
			case SaveFailures:
				db = n.Entries
				err = r.ReportSaved(&path)
			case Timestamp:
				err = r.ReportTimestamp(now)
			case Replay:
				if n.Fallback != nil {
					t.Fatal("unexpected fallback")
				}
				var value uint64
				if len(n.Words) > 0 {
					value = n.Words[0]
				}
				tr := TrialReport{Words: []uint64{value, 1001, 0}, Spans: []Span{{End: 1}}}
				if !fixed && value >= 42 {
					tr.Outcome, tr.Origin, tr.Value = Failed, origin, uint32(value)
					tr.Message = fmt.Sprintf("x=%d", value)
				}
				err = r.ReportTrial(tr)
			case Explore:
				if !fixed {
					t.Fatal("skipped failing saved entry")
				}
				err = r.ReportTrial(TrialReport{})
			case Result:
				return n
			default:
				t.Fatalf("unexpected need %T", n)
			}
			check(t, err)
		}
	}
	f := drive(false).Failure
	if f == nil || f.Kind != PropertyFailure || f.Label != "AssertionFailed" || f.Message != "x=42" ||
		f.Origin == nil || *f.Origin != origin || f.Value == nil || *f.Value != 42 || f.ShrinkTrials == 0 ||
		f.InitialAtoms != 1 || f.MinimalAtoms != 1 || f.Token == nil || *f.Token != minimal ||
		f.SavedTo == nil || *f.SavedTo != path || !slices.Equal(db, []FailureEntry{{id, origin, minimal, false, now}}) {
		t.Fatalf("failure=%+v db=%+v", f, db)
	}
	cfg.Replay = f.Token
	if replay := drive(false).Failure; replay == nil || replay.Message != f.Message || replay.ShrinkTrials != 0 {
		t.Fatalf("replay=%+v", replay)
	}
	cfg.Replay = nil
	if res := drive(true); res.Failure != nil || res.Runs != 100 || len(db) != 0 {
		t.Fatalf("fixed=%+v db=%+v", res, db)
	}
}
