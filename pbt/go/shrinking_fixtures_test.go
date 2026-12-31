package pbt

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

// Shrinking and the targeting needle use the same fixture fields for a failure.
type challengeFixture struct {
	ID                                    string
	Seed                                  uint64 `json:"seed,string"`
	MaxRuns, TargetSteps, MaxShrinkTrials int
	Generator                             fixtureGenerator
	ExpectedMinimalValue                  any
	ExpectedMinimalTape                   generatorFixtureTape
	ExpectedMinimalToken                  string
	ExpectedSecondaryMinimalValues        []any
}

func (c challengeFixture) options() []RunOption {
	return []RunOption{
		WithSeed(c.Seed), WithRuns(c.MaxRuns), WithTargetSteps(c.TargetSteps),
		WithShrinkLimits(c.MaxShrinkTrials, 200), WithFailureDir("none"),
		WithSlowCase(0), WithGenerationTimeout(0),
	}
}

func checkChallengeValue(t *testing.T, got, want any) {
	t.Helper()
	switch v := got.(type) {
	case []byte:
		got = map[string]string{"$bytes": fmt.Sprintf("%x", v)}
	case float64:
		got = fixtureFloat(v)
		// Ignore the explanatory "approx" field, not the exact IEEE-754 bits.
		if obj, ok := want.(map[string]any); ok && obj["$floatBits"] != nil {
			want = map[string]any{"$floatBits": obj["$floatBits"]}
		}
	case *big.Int:
		got = fixtureBigInt(v)
	}
	actual, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(actual) != string(expected) {
		t.Errorf("challenge value = %s, want %s", actual, expected)
	}
}

func checkChallengeMinimum[V any](t *testing.T, c challengeFixture, g Gen[V], property func(*T, V), f *Failure[V]) {
	t.Helper()
	if f == nil || f.Label != "AssertionFailed" || f.Counterexample == nil || f.Origin == nil {
		t.Fatalf("expected a shrunk assertion failure, got %v", f)
	}
	checkChallengeValue(t, *f.Counterexample, c.ExpectedMinimalValue)
	if len(f.Secondary) != len(c.ExpectedSecondaryMinimalValues) {
		t.Fatalf("secondary failures = %v, want minima %v", f.Secondary, c.ExpectedSecondaryMinimalValues)
	}
	for i, other := range f.Secondary {
		checkChallengeValue(t, other.Counterexample, c.ExpectedSecondaryMinimalValues[i])
	}

	token, err := core.DecodeToken(f.Token)
	if err != nil {
		t.Fatal(err)
	}
	if token.Identity == nil || token.Identity.Name != c.ID {
		t.Errorf("token identity = %+v, want %q", token.Identity, c.ID)
	}
	if f.MinimalAtoms != len(c.ExpectedMinimalTape.Atoms) || f.ShrinkTrials == 0 {
		t.Errorf("shrinking reported %d atoms after %d trials, want %d atoms after shrinking", f.MinimalAtoms, f.ShrinkTrials, len(c.ExpectedMinimalTape.Atoms))
	}
	words, spans := c.ExpectedMinimalTape.words(), c.ExpectedMinimalTape.spans()
	if !slices.Equal(token.Words, words) || !slices.Equal(token.Spans, spans) {
		t.Errorf("minimal tape = %v %v, want %v %v", token.Words, token.Spans, words, spans)
	}
	// Run binds its tokens to a test ID. The challenges omit only that identity,
	// not the failing trial's seed (which differs from the campaign seed).
	anonymous, err := core.EncodeToken(token.Seed, "", nil, token.Words, token.Spans)
	if err != nil {
		t.Fatal(err)
	}
	if anonymous != c.ExpectedMinimalToken {
		t.Errorf("minimal token = %s, want %s", anonymous, c.ExpectedMinimalToken)
	}
	replay, err := Run(c.ID, g, property, WithReplay(c.ExpectedMinimalToken), WithFailureDir("none"))
	if err != nil {
		t.Fatal(err)
	}
	r := replay.Failure
	if r == nil || r.Origin == nil || *r.Origin != *f.Origin || r.Counterexample == nil || r.Token != f.Token || r.ShrinkTrials != 0 {
		t.Fatalf("fixture replay did not reproduce the failure without shrinking: %v", r)
	}
	checkChallengeValue(t, *r.Counterexample, c.ExpectedMinimalValue)
}

func checkShrinking[V any](t *testing.T, c challengeFixture, g Gen[V], property func(*T, V)) {
	t.Helper()
	report, err := Run(c.ID, g, property, c.options()...)
	if err != nil {
		t.Fatal(err)
	}
	checkChallengeMinimum(t, c, g, property, report.Failure)
}

func TestShrinkingFixtures(t *testing.T) {
	clearRunOptionsEnv(t)
	var fixtures struct{ Cases []challengeFixture }
	readGeneratorFixture(t, "fixtures/shrinking/challenges.json", &fixtures)
	if len(fixtures.Cases) == 0 {
		t.Fatal("no shrinking challenges")
	}
	for _, c := range fixtures.Cases {
		t.Run(c.ID, func(t *testing.T) { runShrinkingFixture(t, c) })
	}
}

func challengePair(hi int) Gen[[2]int] {
	n := IntRange(0, hi)
	return Record(func(s *Source) [2]int { return [2]int{n.Draw(s), n.Draw(s)} })
}

// The recursive tree and nested record fixtures both sum every integer leaf.
func challengeLeafSum(v any) int {
	sum := 0
	switch x := v.(type) {
	case int:
		return x
	case []any:
		for _, item := range x {
			sum += challengeLeafSum(item)
		}
	case map[string]any:
		for _, field := range x {
			sum += challengeLeafSum(field)
		}
	}
	return sum
}

// Write the example properties in Go rather than interpreting failurePredicate.
func runShrinkingFixture(t *testing.T, c challengeFixture) {
	switch c.ID {
	case "shrink_01_reverse_list":
		checkShrinking(t, c, Slice(IntRange(0, 50), 0, 16), func(p *T, xs []int) {
			reversed := slices.Clone(xs)
			slices.Reverse(reversed)
			p.Assert(slices.Equal(xs, reversed), "not a palindrome")
		})
	case "shrink_02_pair_sum_1000":
		checkShrinking(t, c, challengePair(1000), func(p *T, x [2]int) {
			p.Assert(x[0]+x[1] < 1000, "pair sum")
		})
	case "shrink_03_coupled_equal_pair":
		checkShrinking(t, c, challengePair(30), func(p *T, x [2]int) {
			p.Assert(x[0] != x[1] || x[0] < 10, "equal pair")
		})
	case "shrink_04_bounded_array_sum":
		checkShrinking(t, c, Slice(IntRange(0, 50), 0, 16), func(p *T, xs []int) {
			sum := 0
			for _, n := range xs {
				sum += n
			}
			p.Assert(sum < 100, "array sum")
		})
	case "shrink_05_distinct_elements":
		checkShrinking(t, c, Slice(IntRange(0, 20), 0, 12), func(p *T, xs []int) {
			for i, n := range xs {
				p.Assert(!slices.Contains(xs[:i], n), "duplicate")
			}
		})
	case "shrink_06_unsorted_array":
		checkShrinking(t, c, Slice(IntRange(0, 50), 0, 12), func(p *T, xs []int) {
			p.Assert(slices.IsSorted(xs), "unsorted")
		})
	case "shrink_07_nested_lists_len_3":
		checkShrinking(t, c, Slice(Slice(IntRange(0, 20), 0, 8), 0, 8), func(p *T, lists [][]int) {
			count := 0
			for _, xs := range lists {
				count += len(xs)
			}
			p.Assert(count < 3, "nested length")
		})
	case "shrink_08_negative_int_threshold":
		checkShrinking(t, c, IntRange(-1000, 1000), func(p *T, n int) { p.Assert(n > -42, "negative threshold") })
	case "shrink_09_custom_origin_100":
		checkShrinking(t, c, IntegerRange(0, 500, 100), func(p *T, n int) { p.Assert(n > 50, "custom origin") })
	case "shrink_10_unicode_non_ascii":
		checkShrinking(t, c, String(0, 16), func(p *T, s string) {
			for _, r := range s {
				p.Assert(r < 128, "non-ASCII")
			}
		})
	case "shrink_11_unicode_astral":
		checkShrinking(t, c, String(0, 16), func(p *T, s string) {
			for _, r := range s {
				p.Assert(r <= 0xffff, "astral scalar")
			}
		})
	case "shrink_12_unicode_percent_needle":
		checkShrinking(t, c, String(0, 20), func(p *T, s string) { p.Assert(!strings.Contains(s, "%"), "percent") })
	case "shrink_13_bytes_sum_300":
		checkShrinking(t, c, Bytes(0, 20), func(p *T, b []byte) {
			sum := 0
			for _, n := range b {
				sum += int(n)
			}
			p.Assert(sum < 300, "byte sum")
		})
	case "shrink_14_float64_threshold":
		checkShrinking(t, c, Float64Range(-1000, 1000), func(p *T, x float64) { p.Assert(x < 1.5, "float threshold") })
	case "shrink_15_float64_nan":
		g := Float64Range(-100, 100, FloatOptions{AllowNaN: true, AllowInfinity: true})
		checkShrinking(t, c, g, func(p *T, x float64) { p.Assert(!math.IsNaN(x), "NaN") })
	case "shrink_16_record_fields":
		checkShrinking(t, c, c.Generator.build(), func(p *T, v any) {
			x := v.(map[string]any)
			p.Assert(!x["active"].(bool) || x["count"].(int) < 10 || len(x["tag"].(string)) < 2, "record constraint")
		})
	case "shrink_17_dependent_flatmap":
		g := FlatMap(IntRange(0, 50), func(lo int) Gen[[2]int] {
			return Map(IntRange(lo, lo+100), func(hi int) [2]int { return [2]int{lo, hi} })
		})
		checkShrinking(t, c, g, func(p *T, x [2]int) { p.Assert(x[0] < 5 || x[1]-x[0] < 10, "range") })
	case "shrink_18_recursive_tree_sum":
		checkShrinking(t, c, c.Generator.build(), func(p *T, tree any) { p.Assert(challengeLeafSum(tree) < 10, "tree sum") })
	case "shrink_19_multi_bug_harvesting":
		checkShrinking(t, c, IntRange(-100, 100), func(p *T, n int) {
			if n <= -50 {
				p.FailAs("P_NEG", "negative")
			}
			if n >= 10 {
				p.FailAs("P_POS", "positive")
			}
		})
	case "shrink_20_u64_full_width_borrow":
		g := Record(func(s *Source) [2]uint64 { return [2]uint64{uint64(IntRange(0, 5).Draw(s)), Uint64().Draw(s)} })
		checkShrinking(t, c, g, func(p *T, x [2]uint64) { p.Assert(x[0] < 1 && x[1] < 500, "full-width pair") })
	case "shrink_21_multi_bug_lex_order":
		checkShrinking(t, c, IntRange(0, 100), func(p *T, n int) {
			switch {
			case n >= 80:
				p.FailAs("P_PRI", "primary")
			case n == 40:
				p.FailAs("P_Z", "z")
			case n == 60:
				p.FailAs("P_M", "m")
			case n == 70:
				p.FailAs("P_A", "a")
			}
		})
	case "shrink_22_full_collection_delete":
		checkShrinking(t, c, c.Generator.build(), func(p *T, v any) { p.Assert(challengeLeafSum(v) < 30, "record sum") })
	case "shrink_23_constant_from_toward_first":
		g := ConstantFrom("add", "delete", "update", "remove")
		checkShrinking(t, c, g, func(p *T, s string) { p.Assert(!strings.Contains(s, "e"), "contains e") })
	case "shrink_24_int128_negative_toward_origin":
		limit := new(big.Int).Lsh(big.NewInt(1), 70)
		checkShrinking(t, c, Int128Range(new(big.Int).Neg(limit), limit), func(p *T, n *big.Int) {
			p.Assert(n.Cmp(big.NewInt(-5)) > 0, "int128 threshold")
		})
	default:
		t.Fatalf("unhandled shrinking challenge %q", c.ID)
	}
}
