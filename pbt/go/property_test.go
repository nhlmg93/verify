package pbt

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestCheckNativeReplay(t *testing.T) {
	if os.Getenv("VERIFY_TEST_CHILD") == "yes" {
		t.Run("round+trip's/input", func(t *testing.T) {
			Check(t, IntRange(0, 200), func(c *T, v int) {
				if os.Getenv("VERIFY_TEST_FIXED") == "" && v >= 42 {
					c.Fatalf("planted defect at %d", v)
				}
			}, WithSeed(42))
		})
		return
	}
	clearRunOptionsEnv(t)
	t.Setenv("PBT_FAILURE_DIR", t.TempDir())
	t.Setenv("VERIFY_TEST_CHILD", "yes")
	t.Setenv("VERIFY_TEST_FIXED", "")
	run := func(fail bool) string {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCheckNativeReplay$", "-test.v")
		output, err := cmd.CombinedOutput()
		if (err != nil) != fail {
			t.Fatalf("child: %v\n%s", err, output)
		}
		return string(output)
	}
	output := run(true)
	const want = `go test -count=1 -run '^TestCheckNativeReplay$/^round\+trip'\''s$/^input$'`
	if !strings.Contains(output, want) || !strings.Contains(output, "Counterexample: 42") || !strings.Contains(output, "Saved to:") {
		t.Fatal(output)
	}
	_, token, ok := strings.Cut(output, "Replay: PBT_REPLAY=")
	if !ok {
		t.Fatal(output)
	}
	t.Setenv("PBT_REPLAY", strings.Fields(token)[0])
	if got := run(true); !strings.Contains(got, "planted defect at 42") {
		t.Fatal(got)
	}
	t.Setenv("VERIFY_TEST_FIXED", "yes")
	if got := run(false); !strings.Contains(got, "PASS: TestCheckNativeReplay/round") {
		t.Fatal(got)
	}
}

func TestGeneratorAndPropertyPanics(t *testing.T) {
	clearRunOptionsEnv(t)
	opts := []RunOption{WithFailureDir("none"), WithSeed(42)}
	_, err := Run(t.Name(), Map(Int(), func(int) int { panic("draw error") }), func(*T, int) {}, opts...)
	if err == nil || !strings.Contains(err.Error(), "generator panic: draw error") {
		t.Fatal(err)
	}
	got, err := Run(t.Name(), IntRange(0, 100), func(c *T, x int) {
		if x >= 5 {
			panic([]string{"boom"})
		}
	}, opts...)
	if err != nil || got.Failure == nil || got.Failure.Origin.Verdict != "defect" || *got.Failure.Counterexample != 5 || !strings.Contains(got.Failure.Error(), "panic: [boom]") {
		t.Fatalf("%v %+v", err, got.Failure)
	}
}

func TestPinnedAndDisabledPersistence(t *testing.T) {
	clearRunOptionsEnv(t)
	got, err := Run(t.Name(), Constant("ok"), func(c *T, x string) { c.Assert(x == "ok", "bad string") }, WithExample("bad"), WithMaxValueChars(2))
	if err != nil || got.Failure == nil || *got.Failure.Example != 0 || *got.Failure.Counterexample != "bad" || got.Failure.Token != "" || !strings.Contains(got.Failure.Error(), "…") {
		t.Fatalf("%v %+v", err, got)
	}
	got, err = Run(t.Name(), Constant("ok"), func(c *T, x string) { c.Assert(x == "ok", "bad string") }, WithExpectedFailure("bad"), WithFailureDir("none"))
	if err != nil || got.Failure != nil {
		t.Fatalf("%v %+v", err, got)
	}
	got, err = Run(t.Name(), Constant("ok"), func(c *T, x string) {}, WithExpectedFailure("bad"), WithFailureDir("none"))
	if err != nil || got.Failure == nil || got.Failure.Label != "UnexpectedPass" {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestParallelRuns(t *testing.T) {
	clearRunOptionsEnv(t)
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("parallel/%d", i)
			gen := IntRange(0, 1000)
			property := func(c *T, x int) {
				if x > i {
					c.FailAs("limit", "off by one")
				}
			}
			options := []RunOption{WithSeed(uint64(i)), WithFailureDir(dir)}
			report, err := Run(id, gen, property, options...)
			if err != nil || report.Failure == nil || *report.Failure.Counterexample != i+1 {
				t.Errorf("%s: %v %v", id, err, report.Failure)
				return
			}
			again, err := Run(id, gen, property, WithReplay(report.Failure.Token), WithFailureDir("none"))
			if err != nil || again.Failure == nil || *again.Failure.Counterexample != i+1 {
				t.Errorf("%s replay: %v %v", id, err, again.Failure)
			}
		}()
	}
	wg.Wait()
}

func TestSamplingMatchesExploration(t *testing.T) {
	clearRunOptionsEnv(t)
	gen := Label("row", Label("row", Slice(IntRange(-10, 10), 1, 5)))
	samples, err := gen.Sample(42, 12)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	report, err := Run(t.Name(), gen, func(c *T, x []int) {
		c.Assert(slices.Equal(samples[i].Value, x), "sample mismatch")
		c.Collect("length", fmt.Sprint(len(x)))
		i++
	}, WithSeed(42), WithRuns(12), WithStats(true), WithFailureDir("none"))
	if err != nil || report.Failure != nil || len(report.Output) == 0 || len(report.Statistics) == 0 || i != 12 {
		t.Fatalf("%v %+v", err, report)
	}
	for _, s := range samples {
		v, err := gen.Regenerate(s.Token)
		if err != nil || !reflect.DeepEqual(v, s.Value) || !slices.Equal(s.Labels, []string{"row"}) {
			t.Fatalf("%v %+v", err, s)
		}
		if _, err := Int().Regenerate(s.Token); err == nil {
			t.Fatal("accepted incompatible token")
		}
	}
	if _, err := gen.Sample(42, -1); err == nil {
		t.Fatal("accepted negative count")
	}
	if _, err := gen.Regenerate("malformed"); err == nil {
		t.Fatal("accepted invalid token")
	}
	if _, err := Filter(Int(), func(int) bool { return false }).Sample(1, 2); err == nil {
		t.Fatal("expected filter error")
	}
}

func TestCoverageDecisions(t *testing.T) {
	clearRunOptionsEnv(t)
	var fixtures struct {
		Cases []struct {
			ID, ExpectedStatus string
			Runs, Hits         int
			MinPercent         float64
		}
	}
	readGeneratorFixture(t, "fixtures/coverage/decisions.json", &fixtures)
	if len(fixtures.Cases) == 0 {
		t.Fatal("no coverage cases")
	}
	for _, tc := range fixtures.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			attempts := 0
			report, err := Run(t.Name(), Constant(1), func(c *T, _ int) {
				attempts++
				// An undecided coverage check asks for another batch. Terminate
				// that batch immediately so we inspect the decision at tc.Runs.
				if attempts > tc.Runs {
					c.Target("stop", math.NaN())
				}
				c.Cover("seen", attempts <= tc.Hits)
			}, WithSeed(1), WithRuns(tc.Runs), WithCoverage("seen", tc.MinPercent), WithFailureDir("none"))
			if err != nil || len(report.Coverage) != 1 || report.Coverage[0].Status != tc.ExpectedStatus || report.Coverage[0].Runs != tc.Hits || (attempts > tc.Runs) != (tc.ExpectedStatus == "undecided") {
				t.Fatalf("%v %+v", err, report)
			}
		})
	}
}
