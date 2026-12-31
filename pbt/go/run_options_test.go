package pbt

import (
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

func clearRunOptionsEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"PBT_PROFILE", "PBT_REPLAY", "PBT_REPLAY_FILE", "PBT_SEED", "PBT_MAX_RUNS", "PBT_MAX_VALUE_CHARS", "PBT_FAILURE_DIR", "PBT_STATS"} {
		t.Setenv(key, "")
	}
}

func resolvedOptions(t *testing.T, opts ...RunOption) runOptions[int] {
	t.Helper()
	got, err := resolveOptions[int](t.Name(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRunOptionsDefaults(t *testing.T) {
	clearRunOptionsEnv(t)
	got := resolvedOptions(t)
	slow, total := uint64(2000), uint64(30000)
	want := core.Profile{Name: "pr", MaxRuns: 100, TargetSteps: 50, MaxShrinkTrials: 1000, MaxShrinkStalls: 200, SlowCaseMS: &slow, TotalGenerationTimeoutMS: &total}
	if !reflect.DeepEqual(got.cfg.Profile, want) || got.cfg.TestID != t.Name() || got.cfg.TestFile != nil || got.cfg.Replay != nil ||
		got.cfg.ShowStats || got.failureDir != "" || got.maxValueChars != 10000 {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	if resolvedOptions(t, WithSeed(0)).cfg.Seed != 0 {
		t.Fatal("explicit zero seed replaced by entropy")
	}
}

func TestRunOptionsPrecedence(t *testing.T) {
	clearRunOptionsEnv(t)
	opts := []RunOption{WithRuns(3), WithTargetSteps(0), WithShrinkLimits(5, 2), WithSlowCase(0), WithGenerationTimeout(15 * time.Millisecond),
		WithProfile("nightly"), WithSeed(42), WithFailureDir(" NoNe "), WithMaxValueChars(15), WithStats(false)}
	t.Setenv("PBT_MAX_RUNS", " \t")
	t.Setenv("PBT_FAILURE_DIR", " ")
	got := resolvedOptions(t, opts...)
	budget := uint64(15)
	want := core.Profile{Name: "nightly", MaxRuns: 3, MaxShrinkTrials: 5, MaxShrinkStalls: 2, TotalGenerationTimeoutMS: &budget}
	if !reflect.DeepEqual(got.cfg.Profile, want) || got.cfg.Seed != 42 || got.failureDir != "none" || got.maxValueChars != 15 || got.cfg.ShowStats {
		t.Fatalf("options did not refine code profile: %+v", got)
	}

	t.Setenv("PBT_PROFILE", " nightly ")
	t.Setenv("PBT_SEED", " 0Xffffffffffffffff ")
	t.Setenv("PBT_MAX_VALUE_CHARS", "0")
	t.Setenv("PBT_FAILURE_DIR", " saved failures ")
	t.Setenv("PBT_STATS", " TrUe ")
	got = resolvedOptions(t, opts...)
	slow := uint64(10000)
	want = core.Profile{Name: "nightly", MaxRuns: 1000, TargetSteps: 250, MaxShrinkTrials: 5000, MaxShrinkStalls: 500, SlowCaseMS: &slow}
	if !reflect.DeepEqual(got.cfg.Profile, want) || got.cfg.Seed != math.MaxUint64 || got.failureDir != "saved failures" || got.maxValueChars != 0 || !got.cfg.ShowStats {
		t.Fatalf("PBT_PROFILE did not replace code budgets: %+v", got)
	}

	t.Setenv("PBT_MAX_RUNS", " 007\n")
	t.Setenv("PBT_SEED", "010")
	t.Setenv("PBT_FAILURE_DIR", " NONE\n")
	t.Setenv("PBT_STATS", "1")
	got = resolvedOptions(t, opts...)
	want.MaxRuns = 7
	if !reflect.DeepEqual(got.cfg.Profile, want) || got.cfg.Seed != 10 || got.failureDir != "none" || !got.cfg.ShowStats {
		t.Fatalf("run/seed overrides: %+v", got)
	}
	t.Setenv("PBT_STATS", "false")
	if resolvedOptions(t).cfg.ShowStats || !resolvedOptions(t, WithStats(true)).cfg.ShowStats {
		t.Fatal("PBT_STATS and WithStats should be additive")
	}
}

func TestRunOptionsReplay(t *testing.T) {
	clearRunOptionsEnv(t)
	t.Setenv("PBT_PROFILE", "unknown")
	t.Setenv("PBT_SEED", "invalid")
	t.Setenv("PBT_MAX_RUNS", "-1")
	const token = "tpbt2_VFBCVAIAAAAAAAAAAAMBAAH0A-kHAAAkDK43"
	opts := []RunOption{WithSeed(999), WithReplay(token), WithProfile("pr"), WithRuns(20), WithTargetSteps(15)}
	got := resolvedOptions(t, opts...)
	if got.cfg.Replay == nil || *got.cfg.Replay != token || got.cfg.Seed != 0 || got.cfg.Profile != (core.Profile{Name: "replay", MaxRuns: 1}) {
		t.Fatalf("replay should bypass search settings: %+v", got)
	}
	if _, err := resolveOptions[int]("another property", opts); err != nil {
		t.Fatalf("per-call replay was incorrectly claimed: %v", err)
	}

	envToken, err := core.EncodeToken(9, t.Name(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PBT_REPLAY", " "+envToken+"\n")
	for range 2 {
		got = resolvedOptions(t, opts...)
		if got.cfg.Replay == nil || *got.cfg.Replay != envToken {
			t.Fatal("PBT_REPLAY did not override WithReplay")
		}
	}
	if _, err := resolveOptions[int]("another property", nil); err == nil || !strings.Contains(err.Error(), "replay one property at a time") {
		t.Fatalf("shared PBT_REPLAY was not guarded: %v", err)
	}
	t.Setenv("PBT_MAX_VALUE_CHARS", "-1")
	if _, err := resolveOptions[int](t.Name(), opts); err == nil {
		t.Fatal("replay ignored an invalid report option")
	}
}

func TestRunOptionsExamplesAndCoverage(t *testing.T) {
	clearRunOptionsEnv(t)
	opts := []RunOption{WithRuns(0), WithExample(5), WithExpectedFailure(7), WithExample(0),
		WithCoverage("second", 10), WithCoverage("first", 0), WithCoverage("second", 97.5),
		WithSuppressedHealthChecks(TooSlow, DataTooLarge), WithSuppressedHealthChecks(TooSlow)}
	got := resolvedOptions(t, opts...)
	if got.cfg.Profile.MaxRuns != 0 || !slices.Equal(got.examples, []int{5, 7, 0}) || !slices.Equal(got.cfg.Examples, []bool{false, true, false}) ||
		!slices.Equal(got.cfg.Coverage, []core.CoverageRequirement{{Label: "second", MinPercent: 97.5}, {Label: "first", MinPercent: 0}}) ||
		!slices.Equal(got.cfg.Suppressed, []core.HealthCheck{core.TooSlow, core.DataTooLarge}) {
		t.Fatalf("misaligned or reordered options: %+v", got)
	}
	if _, err := resolveOptions[string](t.Name(), opts); err == nil {
		t.Fatal("integer examples accepted for a string property")
	}
	values, err := resolveOptions[any](t.Name(), []RunOption{WithExample[any](nil), WithExpectedFailure[*int](nil), WithExample(2)})
	if err != nil || !reflect.DeepEqual(values.examples, []any{nil, (*int)(nil), 2}) {
		t.Fatalf("nil or interface examples: %v, %v", values.examples, err)
	}
}

func TestRunOptionsBudgetBounds(t *testing.T) {
	clearRunOptionsEnv(t)
	// Even if every trial is rejected, the count sent back over the ABI
	// must fit in uint32. Coverage can extend the target a further 100x.
	for _, tc := range []struct {
		limit int
		opts  []RunOption
	}{
		{math.MaxUint32 / 10, nil},
		{math.MaxUint32 / 1000, []RunOption{WithCoverage("rare", 0)}},
	} {
		t.Setenv("PBT_MAX_RUNS", strconv.Itoa(tc.limit))
		if got := resolvedOptions(t, tc.opts...).cfg.Profile.MaxRuns; got != tc.limit {
			t.Fatalf("got %d runs, want %d", got, tc.limit)
		}
		t.Setenv("PBT_MAX_RUNS", strconv.Itoa(tc.limit+1))
		if _, err := resolveOptions[int](t.Name(), tc.opts); err == nil {
			t.Errorf("accepted unsafe attempt budget for %d runs", tc.limit+1)
		}
	}
	t.Setenv("PBT_MAX_RUNS", "")
	limit := time.Duration(math.MaxInt64).Truncate(time.Millisecond)
	p := resolvedOptions(t, WithSlowCase(limit), WithGenerationTimeout(0), WithShrinkLimits(0, 0)).cfg.Profile
	if p.SlowCaseMS == nil || *p.SlowCaseMS != uint64(limit.Milliseconds()) || p.TotalGenerationTimeoutMS != nil || p.MaxShrinkTrials != 0 || p.MaxShrinkStalls != 0 {
		t.Fatalf("limits did not survive conversion: %+v", p)
	}
}

func TestRunOptionsRejectInvalidEnvironment(t *testing.T) {
	clearRunOptionsEnv(t)
	for key, values := range map[string][]string{
		"PBT_SEED":            {"0x", "-1", "+1", "0x+1", "0x1_2", "0b10", "1_000", "18446744073709551616", "0x10000000000000000"},
		"PBT_PROFILE":         {"unknown", "replay"},
		"PBT_MAX_RUNS":        {"0", "-1", "+1", "2.5", "0x10", "4294967296"},
		"PBT_MAX_VALUE_CHARS": {"-1", "+1", "1e3", strconv.FormatUint(math.MaxUint64, 10)},
	} {
		t.Run(key, func(t *testing.T) {
			for _, raw := range values {
				t.Setenv(key, raw)
				if _, err := resolveOptions[int](t.Name(), nil); err == nil || !strings.Contains(err.Error(), key) {
					t.Errorf("%s=%q: got %v", key, raw, err)
				}
			}
		})
	}
}

func TestRunOptionsRejectInvalidSettings(t *testing.T) {
	clearRunOptionsEnv(t)
	t.Setenv("PBT_MAX_VALUE_CHARS", "10")
	for _, id := range []string{"", "\xff", strings.Repeat("a", 65537)} {
		if _, err := resolveOptions[int](id, nil); err == nil {
			t.Errorf("accepted invalid test identity (%d bytes)", len(id))
		}
	}
	for name, opt := range map[string]RunOption{
		"nil option":              nil,
		"unknown profile":         WithProfile("unknown"),
		"missing token":           WithProfile("replay"),
		"blank token":             WithReplay(" "),
		"negative value limit":    WithMaxValueChars(-1),
		"negative runs":           WithRuns(-1),
		"overflowing runs":        WithRuns(math.MaxUint32 + 1),
		"negative steps":          WithTargetSteps(-1),
		"overflowing steps":       WithTargetSteps(math.MaxUint32 + 1),
		"negative trials":         WithShrinkLimits(-1, 1),
		"negative stalls":         WithShrinkLimits(1, -1),
		"overflowing trials":      WithShrinkLimits(math.MaxUint32+1, 1),
		"overflowing stalls":      WithShrinkLimits(1, math.MaxUint32+1),
		"negative slow threshold": WithSlowCase(-time.Millisecond),
		"negative timeout":        WithGenerationTimeout(-1),
		"sub-ms slow threshold":   WithSlowCase(time.Microsecond),
		"fractional timeout":      WithGenerationTimeout(time.Millisecond + 1),
		"infinite coverage":       WithCoverage("bad", math.Inf(1)),
		"NaN coverage":            WithCoverage("bad", math.NaN()),
		"negative coverage":       WithCoverage("bad", -0.1),
		"excessive coverage":      WithCoverage("bad", 100.1),
		"non-UTF8 label":          WithCoverage("\xff", 0),
		"unsuppressible check":    WithSuppressedHealthChecks(3),
		"nil int example":         WithExample[any](nil),
	} {
		if _, err := resolveOptions[int](t.Name(), []RunOption{opt}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
