package pbt

import (
	"maps"
	"math"
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

type targetingFixture struct {
	challengeFixture
	ExpectedStatus, ExpectedFailedPhase string
	ExpectedFailedStep                  int
	ExpectedPhase4Steps                 []struct {
		Step   int
		Status string
		Value  any
		Scores map[string]float64
	}
	ExpectedBestByLabel map[string]struct {
		Score float64
		Value any
		Tape  generatorFixtureTape
	}
}

func (c *targetingFixture) property(p *T, x any) {
	switch c.ID {
	case "target_01_unimodal_climb":
		p.Target("near-777", -math.Abs(float64(x.(int)-777)))
	case "target_02_boundary_clamping":
		p.Target("max-int", float64(x.(int)))
	case "target_03_multi_label_lex_order":
		pair := x.([]any)
		p.Target("zeta", float64(pair[0].(int)))
		p.Target("alpha", float64(pair[1].(int)))
	case "target_04_same_label_trial_max":
		for _, n := range x.([]any) {
			p.Target("peak", float64(n.(int)))
		}
	case "target_05_tie_break_shortlex":
		p.Target("flat", 1)
	case "target_06_string_overrun_fallback":
		p.Target("len", float64(utf8.RuneCountInString(x.(string))))
	case "target_07_unmutable_singleton_skipped":
		p.Target("singleton", float64(x.(int)))
	case "target_08_phase4_needle_failure_and_shrink":
		n := x.(int)
		p.Target("near-333", -math.Abs(float64(n-333)))
		p.Assert(n != 333, "needle")
	case "target_09_usage_error_nan":
		p.Target("bad", math.NaN())
	case "target_10_usage_error_pos_inf":
		p.Target("bad", math.Inf(1))
	case "target_11_usage_error_neg_inf":
		p.Target("bad", math.Inf(-1))
	default:
		panic("unhandled targeting challenge: " + c.ID)
	}
}

type targetingDraw struct {
	mode   sourceMode
	value  any
	words  []uint64
	spans  []core.Span
	scores map[string]float64 // nil if the property did not return normally
}

func TestTargetingFixtures(t *testing.T) {
	clearRunOptionsEnv(t)
	var fixtures struct{ Cases []targetingFixture }
	readGeneratorFixture(t, "fixtures/targeting/challenges.json", &fixtures)
	if len(fixtures.Cases) == 0 {
		t.Fatal("no targeting challenges")
	}
	for _, c := range fixtures.Cases {
		t.Run(c.ID, func(t *testing.T) { runTargetingFixture(t, c) })
	}
}

func runTargetingFixture(t *testing.T, c targetingFixture) {
	// Only Phase 4 draws have a fallback RNG. Observe the actual Go draws,
	// without predicting the engine's mutations or counting shrink replays.
	g := c.Generator.build()
	var draws []targetingDraw
	observed := NewGen(func(s *Source) any {
		x := g.Draw(s)
		words, spans := s.tape()
		draws = append(draws, targetingDraw{mode: s.mode, value: x, words: words, spans: spans})
		return x
	})
	report, err := Run(c.ID, observed, func(p *T, x any) {
		c.property(p, x)
		scores := make(map[string]float64)
		for _, target := range p.report.Targets {
			if previous, ok := scores[target.Label]; !ok || target.Score > previous {
				scores[target.Label] = target.Score
			}
		}
		draws[len(draws)-1].scores = scores
	}, c.options()...)
	if err != nil {
		t.Fatal(err)
	}
	if c.ExpectedStatus == "usageError" {
		f := report.Failure
		if f == nil || f.Label != "UsageError" || f.Token != "" || len(draws) != 1 {
			t.Fatalf("expected immediate target usage error, got %v after %d draws", f, len(draws))
		}
		return
	}
	if report.Runs != c.MaxRuns || report.Rejected != 0 {
		t.Fatalf("exploration: %d runs, %d rejected, want %d valid runs", report.Runs, report.Rejected, c.MaxRuns)
	}
	var mutations []targetingDraw
	for _, draw := range draws {
		if draw.mode == fallbackMode {
			mutations = append(mutations, draw)
		}
	}
	switch c.ExpectedStatus {
	case "ok":
		if report.Failure != nil {
			t.Fatal(report.Failure)
		}
		checkTargetBests(t, c, report.Targets, draws)
	case "failed":
		if c.ExpectedFailedPhase != "phase4" || len(mutations) != c.ExpectedFailedStep+1 || mutations[c.ExpectedFailedStep].scores != nil {
			t.Fatalf("expected failure at %s step %d, got %d mutations", c.ExpectedFailedPhase, c.ExpectedFailedStep, len(mutations))
		}
		checkChallengeValue(t, mutations[c.ExpectedFailedStep].value, c.ExpectedMinimalValue)
		mutations = mutations[:c.ExpectedFailedStep]
		checkChallengeMinimum(t, c.challengeFixture, g, c.property, report.Failure)
	default:
		t.Fatalf("unknown targeting status %q", c.ExpectedStatus)
	}

	// A skipped singleton step never calls the generator or property.
	i := 0
	for _, step := range c.ExpectedPhase4Steps {
		if step.Status == "skipped" {
			continue
		}
		if step.Status != "ok" || i >= len(mutations) {
			t.Fatalf("missing Phase 4 step %d (%s)", step.Step, step.Status)
		}
		got := mutations[i]
		checkChallengeValue(t, got.value, step.Value)
		if !maps.Equal(got.scores, step.Scores) {
			t.Errorf("Phase 4 step %d scores = %v, want %v", step.Step, got.scores, step.Scores)
		}
		i++
	}
	if i != len(mutations) {
		t.Errorf("Phase 4 ran %d mutations, want %d", len(mutations), i)
	}
}

func checkTargetBests(t *testing.T, c targetingFixture, targets []TargetBest, draws []targetingDraw) {
	t.Helper()
	if len(targets) != len(c.ExpectedBestByLabel) {
		t.Fatalf("reported %d targets, want %d", len(targets), len(c.ExpectedBestByLabel))
	}
	for label, want := range c.ExpectedBestByLabel {
		if !slices.Contains(targets, TargetBest{Label: label, Score: want.Score}) {
			t.Errorf("best scores = %v, want %q = %g", targets, label, want.Score)
		}
		// The ABI reports the score but not the archived tape. Require a real
		// trial with that score, the fixture's exact tape and its value.
		words, spans := want.Tape.words(), want.Tape.spans()
		index := slices.IndexFunc(draws, func(d targetingDraw) bool {
			score, ok := d.scores[label]
			return ok && score == want.Score && slices.Equal(d.words, words) && slices.Equal(d.spans, spans)
		})
		if index < 0 {
			t.Errorf("no trial scored %g for %q on tape %v %v", want.Score, label, words, spans)
			continue
		}
		checkChallengeValue(t, draws[index].value, want.Value)
	}
}
