package pbt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPanicNilIsNotSuccess(t *testing.T) {
	clearRunOptionsEnv(t)
	t.Setenv("GODEBUG", "panicnil=1")
	opts := []RunOption{WithFailureDir("none"), WithSeed(1)}
	report, err := Run(t.Name(), Constant(1), func(*T, int) { panic(nil) }, opts...)
	if err != nil || report.Failure == nil || report.Failure.Origin == nil || report.Failure.Origin.Verdict != "defect" {
		t.Fatalf("property panic(nil): %v %+v", err, report)
	}
	for _, gen := range []Gen[int]{NewGen(func(*Source) int { panic(nil) }), NewGen(func(*Source) int { panic([]string{"boom"}) })} {
		_, err = Run(t.Name(), gen, func(*T, int) { t.Error("property ran after generator failed") }, opts...)
		if err == nil || !strings.Contains(err.Error(), "generator panic") {
			t.Fatalf("generator panic: %v", err)
		}
	}
}

func TestFileReplay(t *testing.T) {
	clearRunOptionsEnv(t)
	dir := filepath.Join(t.TempDir(), "someone's cases")
	opts := []RunOption{WithFailureDir(dir), WithSeed(42), WithShrinkLimits(0, 0)}
	gen := Slice(Uint64(), 16_000, 16_000)
	check := func(c *T, xs []uint64) { c.Assert(len(xs) == 0, "large token") }
	report, err := Run(t.Name(), gen, check, opts...)
	f := report.Failure
	if err != nil || f == nil || len(f.Token) < 131072 || !strings.HasPrefix(f.ReplayCommand(), "PBT_REPLAY_FILE='") || len(f.ReplayCommand()) >= 1024 {
		t.Fatalf("large replay command: %v %v", err, f)
	}
	disabled, err := Run(t.Name(), gen, check, append(opts, WithFailureDir("none"))...)
	if err != nil || disabled.Failure == nil || !strings.Contains(disabled.Failure.Error(), f.Token) {
		t.Fatal("disabled store dropped oversized replay token")
	}
	t.Setenv("PBT_REPLAY_FILE", f.replayPath)
	r, err := Run(t.Name(), gen, check, opts...)
	if err != nil || r.Failure == nil || r.Failure.Token != f.Token {
		t.Fatalf("large replay mismatch: %v", err)
	}
	t.Setenv("PBT_REPLAY", "dup")
	if _, err := replayEnvironment(); err == nil {
		t.Fatal("two sources selected")
	}
	t.Setenv("PBT_REPLAY", "")
	if err := os.WriteFile(f.replayPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := replayEnvironment(); err == nil {
		t.Fatal("empty replay file accepted")
	}
	t.Setenv("PBT_REPLAY_FILE", filepath.Join(dir, "missing"))
	if _, err := replayEnvironment(); err == nil {
		t.Fatal("missing replay file accepted")
	}
}

func TestNestedPropertyReplay(t *testing.T) {
	clearRunOptionsEnv(t)
	for _, name := range []string{t.Name(), t.Name() + "/child"} {
		pkg := testPackage()
		bad, err := Run(name, Int(), func(c *T, x int) { c.Fatalf("planted") }, WithFailureDir("none"), WithSeed(1), func(s *runSettings) { s.cfg.TestFile = &pkg })
		if err != nil || bad.Failure == nil || bad.Failure.Token == "" {
			t.Fatalf("invalid baseline: %+v %v", bad, err)
		}
		t.Setenv("PBT_REPLAY", bad.Failure.Token)
		calls := 0
		for _, id := range []string{t.Name() + "/child", t.Name()} {
			Check(&namedTest{T: t, id: id}, Int(), func(*T, int) {
				calls++
				if id != name {
					t.Errorf("ran %s for %s", id, name)
				}
			})
		}
		if calls != 1 {
			t.Fatalf("ran %d callbacks", calls)
		}
		t.Setenv("PBT_REPLAY", "")
	}
}

func TestMissingNestedReplay(t *testing.T) {
	if os.Getenv("VERIFY_MISSING_CHILD") == "1" {
		Check(t, Int(), func(*T, int) { t.Fatal("wrong property ran") })
		t.Run("new-name", func(t *testing.T) { t.Fatal("unselected sibling ran") })
		return
	}
	clearRunOptionsEnv(t)
	bad, err := Run(t.Name()+"/old-name", Int(), func(c *T, _ int) { c.Fatalf("planted") }, WithFailureDir("none"))
	if err != nil || bad.Failure == nil {
		t.Fatalf("baseline: %+v %v", bad, err)
	}
	t.Setenv("VERIFY_MISSING_CHILD", "1")
	t.Setenv("PBT_REPLAY", bad.Failure.Token)
	out, err := exec.Command(os.Args[0], "-test.run=^TestMissingNestedReplay$/^old-name$").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "did not run") {
		t.Fatalf("missing target: %v %s", err, out)
	}
}

type namedTest struct {
	*testing.T
	id string
}

func (n *namedTest) Name() string { return n.id }
