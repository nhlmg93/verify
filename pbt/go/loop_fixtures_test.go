package pbt

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type loopFixture struct {
	ID, TestID, Profile, Replay       string
	Seed                              uint64 `json:"seed,string"`
	MaxRuns, MaxShrinkTrials          int
	Generator                         loopGenerator
	AssumePredicate, FailurePredicate *loopPredicate
	Saved                             []loopEntry
	Expected                          struct {
		Verdict, Token string
		Seed           *uint64 `json:"seed,string"`
		Runs, Rejected int
		Statistics     []Statistic
		MinimalValue   *int
		Saved          []loopEntry
	}
}

// The loop fixtures use an integer inequality filter, not the generator
// fixtures' modEq. All other draws use the same generator adapter.
type loopGenerator struct {
	fixtureGenerator
	Pred struct {
		Op    string
		Value int
	}
}

func (g loopGenerator) build() Gen[any] {
	if g.Kind != "filter" {
		return g.fixtureGenerator.build()
	}
	if g.Pred.Op != "ne" {
		panic("unknown loop filter: " + g.Pred.Op)
	}
	return Filter(g.Gen.build(), func(v any) bool {
		// IntRange draws ints; JSON numeric constants decode as float64.
		return v != g.Pred.Value && v != float64(g.Pred.Value)
	}, cmp.Or(g.MaxTries, 16))
}

type loopPredicate struct {
	Op, Operator string
	Threshold    int
	Branches     []loopPredicate
}

// The first matching branch names the failure that shrinking must preserve.
func (p *loopPredicate) match(value any) string {
	if p == nil {
		return ""
	}
	switch p.Op {
	case "intGe":
		if value.(int) >= p.Threshold {
			return cmp.Or(p.Operator, "assertion")
		}
	case "intLe":
		if value.(int) <= p.Threshold {
			return cmp.Or(p.Operator, "assertion")
		}
	case "multiBug":
		for _, branch := range p.Branches {
			if op := branch.match(value); op != "" {
				return op
			}
		}
	default:
		panic("unknown loop predicate: " + p.Op)
	}
	return ""
}

func (tc *loopFixture) property(trial *T, value any) {
	trial.Assume(tc.AssumePredicate.match(value) == "")
	if op := tc.FailurePredicate.match(value); op != "" {
		trial.FailAs(op, "planted failure")
	}
}

func TestLoopFixtures(t *testing.T) {
	clearRunOptionsEnv(t)
	var fixtures struct{ Cases []loopFixture }
	readGeneratorFixture(t, "fixtures/loop/cases.json", &fixtures)
	if len(fixtures.Cases) == 0 {
		t.Fatal("no loop cases")
	}
	for _, tc := range fixtures.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			dir := t.TempDir()
			path := newFailureStore(dir, tc.TestID).path
			writeLoopEntries(t, path, tc.TestID, tc.Saved)
			t.Setenv("PBT_PROFILE", tc.Profile)
			opts := []RunOption{
				WithFailureDir(dir), WithSeed(tc.Seed), WithRuns(tc.MaxRuns), WithTargetSteps(0),
				WithShrinkLimits(tc.MaxShrinkTrials, 200), WithSlowCase(0), WithGenerationTimeout(0),
			}
			if tc.Replay != "" {
				// Two properties share a replay token. Keep it local to this Run.
				opts = append(opts, WithReplay(tc.Replay))
			}
			gen := tc.Generator.build()
			report, err := Run(tc.TestID, gen, tc.property, opts...)
			tc.checkReport(t, report, err)
			want := tc.Expected.Saved
			for i := range want {
				want[i].TestID = cmp.Or(want[i].TestID, tc.TestID)
			}
			if got := readLoopEntries(t, path); !slices.Equal(got, want) {
				t.Errorf("saved entries in file order:\n got %+v\nwant %+v", got, want)
			}

			// The emitted token alone must reproduce the same failure without shrinking.
			if f := report.Failure; f != nil && f.Token != "" {
				replay, err := Run(tc.TestID, gen, tc.property, WithReplay(f.Token), WithFailureDir("none"))
				if err != nil {
					t.Fatal(err)
				}
				got := replay.Failure
				if got == nil || got.Label != f.Label || got.Token != f.Token || got.ShrinkTrials != 0 ||
					!reflect.DeepEqual(got.Origin, f.Origin) || !reflect.DeepEqual(got.Counterexample, f.Counterexample) {
					t.Errorf("replay of emitted token: got %v, want %v", got, f)
				}
			}
		})
	}
}

func (tc *loopFixture) checkReport(t *testing.T, report Report[any], err error) {
	t.Helper()
	want := tc.Expected
	verdict, token := "passed", ""
	var value, wantValue any
	if err != nil {
		if !strings.Contains(err.Error(), "unknown PBT_PROFILE") {
			t.Fatal(err)
		}
		verdict = "InvalidProfile"
	} else if f := report.Failure; f != nil {
		verdict, token = f.Label, f.Token
		if f.Counterexample != nil {
			value = *f.Counterexample
		}
		if f.Seed != report.Seed {
			t.Errorf("failure seed %d differs from report seed %d", f.Seed, report.Seed)
		}
	}
	if verdict != want.Verdict || report.Runs != want.Runs || report.Rejected != want.Rejected {
		t.Errorf("got %s, %d runs, %d rejected; want %s, %d runs, %d rejected",
			verdict, report.Runs, report.Rejected, want.Verdict, want.Runs, want.Rejected)
	}
	if want.Seed != nil && report.Seed != *want.Seed {
		t.Errorf("seed %d, want %d", report.Seed, *want.Seed)
	}
	if !slices.Equal(report.Statistics, want.Statistics) {
		t.Errorf("statistics %+v, want %+v", report.Statistics, want.Statistics)
	}
	if want.MinimalValue != nil {
		wantValue = *want.MinimalValue
	}
	if value != wantValue || token != want.Token {
		t.Errorf("got counterexample %v, token %q; want %v, %q", value, token, wantValue, want.Token)
	}
}

// Read and write the actual JSONL, not store.load: the fixture checks foreign
// test IDs and their position in the file as well as this property's entries.
type loopEntry struct {
	TestID string `json:"testId"`
	Origin struct {
		Property string `json:"property"`
		Operator string `json:"operator"`
		Verdict  string `json:"verdict"`
	} `json:"origin"`
	Token string `json:"token"`
	Flaky bool   `json:"flaky"`
}

func writeLoopEntries(t *testing.T, path, testID string, entries []loopEntry) {
	t.Helper()
	if len(entries) == 0 {
		return
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	for _, e := range entries {
		e.TestID = cmp.Or(e.TestID, testID)
		row := struct {
			loopEntry
			Version    int    `json:"v"`
			RecordedAt string `json:"recordedAt"`
		}{loopEntry: e, Version: 1}
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func readLoopEntries(t *testing.T, path string) []loopEntry {
	t.Helper()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var entries []loopEntry
	s := bufio.NewScanner(f)
	for s.Scan() {
		var e loopEntry
		if err := json.Unmarshal(s.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return entries
}
