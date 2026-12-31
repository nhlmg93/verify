package pbt

import (
	"cmp"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

// RunOption configures one property. PBT_* environment settings take precedence.
type RunOption func(*runSettings)

type runOptions[V any] struct {
	cfg           core.RunConfig
	examples      []V
	failureDir    string
	maxValueChars int
}

// Keep overrides separate until the profile is known. An explicit zero is
// different from an omitted option, regardless of the order of With calls.
type runSettings struct {
	runOptions[any]
	seed                        *uint64
	runs, targetSteps           *int
	shrinkTrials, shrinkStalls  *int
	slowCase, generationTimeout *time.Duration
}

// WithSeed pins the master seed, including zero. The default is OS entropy.
func WithSeed(seed uint64) RunOption {
	return func(s *runSettings) { s.seed = &seed }
}

// WithProfile selects "pr" (default), "nightly", or "replay" (requires a token).
func WithProfile(name string) RunOption {
	return func(s *runSettings) { s.cfg.Profile.Name = strings.TrimSpace(name) }
}

// WithRuns sets the number of valid random trials. Zero skips exploration.
// The attempt budget must fit in uint32: 10 times runs, or 1000 times with coverage.
func WithRuns(runs int) RunOption {
	return func(s *runSettings) { s.runs = &runs }
}

// WithReplay runs only the supplied token, without searching or shrinking.
func WithReplay(token string) RunOption {
	return func(s *runSettings) {
		trimmed := strings.TrimSpace(token)
		s.cfg.Replay = &trimmed
	}
}

// WithFailureDir sets the saved failure directory. Empty uses .tear-failures;
// "none" disables both reading and writing saved failures.
func WithFailureDir(dir string) RunOption {
	return func(s *runSettings) { s.failureDir = strings.TrimSpace(dir) }
}

// WithExample pins an input to run before saved failures and random trials.
func WithExample[V any](v V) RunOption { return exampleOption(v, false) }

// WithExpectedFailure pins an input that must fail, not pass or be rejected.
func WithExpectedFailure[V any](v V) RunOption { return exampleOption(v, true) }

func exampleOption(value any, expectedFailure bool) RunOption {
	return func(s *runSettings) {
		s.examples = append(s.examples, value)
		s.cfg.Examples = append(s.cfg.Examples, expectedFailure)
	}
}

// WithCoverage requires a label in at least minPercent of valid trials (0 means
// at least once). Repeating a label replaces its threshold in declaration order.
func WithCoverage(label string, minPercent float64) RunOption {
	return func(s *runSettings) {
		for i, req := range s.cfg.Coverage {
			if req.Label == label {
				s.cfg.Coverage[i].MinPercent = minPercent
				return
			}
		}
		s.cfg.Coverage = append(s.cfg.Coverage, core.CoverageRequirement{Label: label, MinPercent: minPercent})
	}
}

// WithTargetSteps limits guided exploration after random trials. Zero disables it.
func WithTargetSteps(steps int) RunOption {
	return func(s *runSettings) { s.targetSteps = &steps }
}

// WithStats requests statistics on passing runs, as does PBT_STATS=1.
func WithStats(enabled bool) RunOption {
	return func(s *runSettings) { s.cfg.ShowStats = enabled }
}

// WithShrinkLimits caps shrink trials and consecutive trials without progress.
func WithShrinkLimits(trials, stalls int) RunOption {
	return func(s *runSettings) { s.shrinkTrials, s.shrinkStalls = &trials, &stalls }
}

// WithSlowCase sets the slow trial threshold in whole milliseconds. Zero disables it.
func WithSlowCase(limit time.Duration) RunOption {
	return func(s *runSettings) { s.slowCase = &limit }
}

// WithGenerationTimeout sets the total exploration budget in whole milliseconds.
// Zero disables it. The core checks elapsed time between trials, not during them.
func WithGenerationTimeout(limit time.Duration) RunOption {
	return func(s *runSettings) { s.generationTimeout = &limit }
}

// WithMaxValueChars limits each printed counterexample value in runes. Zero is unlimited.
func WithMaxValueChars(limit int) RunOption {
	return func(s *runSettings) { s.maxValueChars = limit }
}

// SuppressibleHealthCheck names a health check that may be disabled per property.
type SuppressibleHealthCheck = core.HealthCheck

// Only these three checks can be suppressed; flaky failures always fail the run.
const (
	FilterTooMuch = core.FilterTooMuch
	DataTooLarge  = core.DataTooLarge
	TooSlow       = core.TooSlow
)

// WithSuppressedHealthChecks disables the specified health checks for this run.
func WithSuppressedHealthChecks(checks ...SuppressibleHealthCheck) RunOption {
	checks = slices.Clone(checks)
	return func(s *runSettings) {
		for _, check := range checks {
			if !slices.Contains(s.cfg.Suppressed, check) {
				s.cfg.Suppressed = append(s.cfg.Suppressed, check)
			}
		}
	}
}

func runEnv(name string) string { return strings.TrimSpace(os.Getenv(name)) }

// PBT_REPLAY is process-wide, unlike WithReplay. A token may be replayed
// repeatedly by its owner but not against another property (§7.5).
var replayOwners sync.Map // token -> test ID

func resolveOptions[V any](testID string, options []RunOption) (runOptions[V], error) {
	var out runOptions[V]
	// A larger identity could be encoded but not read back (§7.4).
	if strings.TrimSpace(testID) == "" || !utf8.ValidString(testID) || len(testID) > 65_536 {
		return out, fmt.Errorf("pbt: test ID must be nonblank UTF-8 of at most 65536 bytes")
	}
	var s runSettings
	s.cfg.TestID = testID
	s.cfg.Profile.Name = "pr"
	s.maxValueChars = 10_000
	for i, apply := range options {
		if apply == nil {
			return out, fmt.Errorf("pbt: nil run option at index %d", i)
		}
		apply(&s)
	}
	for i, raw := range s.examples {
		value, ok := raw.(V)
		// A nil interface has no dynamic type for the assertion to match.
		if !ok && !(raw == nil && reflect.TypeFor[V]().Kind() == reflect.Interface) {
			return out, fmt.Errorf("pbt: example %d has type %T, want %v", i+1, raw, reflect.TypeFor[V]())
		}
		out.examples = append(out.examples, value)
	}
	for _, req := range s.cfg.Coverage {
		if !utf8.ValidString(req.Label) || !(req.MinPercent >= 0 && req.MinPercent <= 100) {
			return out, fmt.Errorf("pbt: WithCoverage(%q, %g) requires a UTF-8 label and percentage in [0, 100]", req.Label, req.MinPercent)
		}
	}
	for _, check := range s.cfg.Suppressed {
		if check > TooSlow {
			return out, fmt.Errorf("pbt: health check %d cannot be suppressed", check)
		}
	}
	if err := s.resolveOutput(); err != nil {
		return out, err
	}
	if err := s.resolveSearch(); err != nil {
		return out, err
	}
	out.cfg = s.cfg
	out.failureDir = s.failureDir
	if s.cfg.TestFile != nil && out.failureDir != "none" {
		out.failureDir = packageFailureDir(out.failureDir, *s.cfg.TestFile)
	}
	out.maxValueChars = s.maxValueChars
	return out, nil
}

func (s *runSettings) resolveOutput() error {
	if s.maxValueChars < 0 {
		return fmt.Errorf("pbt: WithMaxValueChars must be nonnegative")
	}
	if raw := runEnv("PBT_MAX_VALUE_CHARS"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, strconv.IntSize-1)
		if err != nil {
			return fmt.Errorf("pbt: invalid PBT_MAX_VALUE_CHARS %q: expected a nonnegative decimal integer", raw)
		}
		s.maxValueChars = int(n)
	}
	s.failureDir = cmp.Or(runEnv("PBT_FAILURE_DIR"), s.failureDir)
	if strings.EqualFold(s.failureDir, "none") {
		s.failureDir = "none"
	}
	stats := runEnv("PBT_STATS")
	s.cfg.ShowStats = s.cfg.ShowStats || stats == "1" || strings.EqualFold(stats, "true")
	return nil
}

func (s *runSettings) resolveSearch() error {
	token, err := replayEnvironment()
	if err != nil {
		return err
	}
	if token != "" {
		if s.cfg.TestFile != nil {
			if err := replayLevel(token, s.cfg.TestID); err != nil {
				return err
			}
		}
		if owner, loaded := replayOwners.LoadOrStore(token, s.cfg.TestID); loaded && owner != s.cfg.TestID {
			return fmt.Errorf("pbt: PBT_REPLAY: replay one property at a time; use go test -run: token already claimed by %q, not %q", owner, s.cfg.TestID)
		}
		s.cfg.Replay = &token
	}
	if s.cfg.Replay != nil {
		if *s.cfg.Replay == "" {
			return fmt.Errorf("pbt: WithReplay requires a nonblank token")
		}
		// The core validates the token and reads its seed. Even malformed
		// PBT_SEED, PBT_PROFILE and PBT_MAX_RUNS must not block replay.
		s.cfg.Profile = core.Profile{Name: "replay", MaxRuns: 1}
		return nil
	}
	if err := s.resolveProfile(); err != nil {
		return err
	}
	if raw := runEnv("PBT_SEED"); raw != "" {
		digits, base := raw, 10
		if strings.HasPrefix(raw, "0x") || strings.HasPrefix(raw, "0X") {
			digits, base = raw[2:], 16
		}
		seed, err := strconv.ParseUint(digits, base, 64)
		if err != nil {
			return fmt.Errorf("pbt: invalid PBT_SEED %q: expected an unsigned decimal or 0x hex uint64", raw)
		}
		s.cfg.Seed = seed
	} else if s.seed != nil {
		s.cfg.Seed = *s.seed
	} else {
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return fmt.Errorf("pbt: generate master seed: %w", err)
		}
		s.cfg.Seed = binary.LittleEndian.Uint64(buf[:])
	}
	return nil
}

func profileBudget[T int | time.Duration](override *T, base T) T {
	if override != nil {
		return *override
	}
	return base
}

func (s *runSettings) resolveProfile() error {
	p := &s.cfg.Profile
	envProfile := runEnv("PBT_PROFILE")
	p.Name = cmp.Or(envProfile, p.Name)
	var slow, total time.Duration
	switch p.Name {
	case "pr":
		p.MaxRuns, p.TargetSteps, p.MaxShrinkTrials, p.MaxShrinkStalls = 100, 50, 1000, 200
		slow, total = 2*time.Second, 30*time.Second
	case "nightly":
		p.MaxRuns, p.TargetSteps, p.MaxShrinkTrials, p.MaxShrinkStalls = 1000, 250, 5000, 500
		slow = 10 * time.Second
	case "replay":
		return fmt.Errorf("pbt: PBT_PROFILE replay requires PBT_REPLAY or WithReplay")
	default:
		return fmt.Errorf("pbt: unknown PBT_PROFILE %q: expected pr, nightly or replay", p.Name)
	}
	// PBT_PROFILE replaces all per-property budgets, even for the same name.
	if envProfile == "" {
		p.MaxRuns = profileBudget(s.runs, p.MaxRuns)
		p.TargetSteps = profileBudget(s.targetSteps, p.TargetSteps)
		p.MaxShrinkTrials = profileBudget(s.shrinkTrials, p.MaxShrinkTrials)
		p.MaxShrinkStalls = profileBudget(s.shrinkStalls, p.MaxShrinkStalls)
		slow = profileBudget(s.slowCase, slow)
		total = profileBudget(s.generationTimeout, total)
	}
	if raw := runEnv("PBT_MAX_RUNS"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || n == 0 {
			return fmt.Errorf("pbt: invalid PBT_MAX_RUNS %q: expected a positive decimal uint32", raw)
		}
		p.MaxRuns = int(n)
	}
	// The ABI also reports rejected trials as uint32. Allow for 10 attempts
	// per valid run (§5.3) and the 100x coverage extension (§8.4).
	maxRuns := math.MaxUint32 / 10
	if len(s.cfg.Coverage) > 0 {
		maxRuns /= 100
	}
	if p.MaxRuns < 0 || p.MaxRuns > maxRuns {
		return fmt.Errorf("pbt: WithRuns or PBT_MAX_RUNS outside safe range [0, %d]: %d", maxRuns, p.MaxRuns)
	}
	if p.TargetSteps < 0 || p.TargetSteps > math.MaxUint32 {
		return fmt.Errorf("pbt: WithTargetSteps outside uint32 range: %d", p.TargetSteps)
	}
	if p.MaxShrinkTrials < 0 || p.MaxShrinkTrials > math.MaxUint32 || p.MaxShrinkStalls < 0 || p.MaxShrinkStalls > math.MaxUint32 {
		return fmt.Errorf("pbt: WithShrinkLimits requires uint32 counts, got %d trials and %d stalls", p.MaxShrinkTrials, p.MaxShrinkStalls)
	}
	if slow < 0 || slow%time.Millisecond != 0 || total < 0 || total%time.Millisecond != 0 {
		return fmt.Errorf("pbt: WithSlowCase and WithGenerationTimeout require nonnegative whole milliseconds")
	}
	if slow != 0 {
		ms := uint64(slow.Milliseconds())
		p.SlowCaseMS = &ms
	}
	if total != 0 {
		ms := uint64(total.Milliseconds())
		p.TotalGenerationTimeoutMS = &ms
	}
	return nil
}
