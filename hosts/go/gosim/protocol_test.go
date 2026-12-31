package gosim

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func helperBinary(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func setScript(t *testing.T, script string) {
	t.Helper()
	t.Setenv(helperEnv, script)
}

func setNames(t *testing.T, names string) {
	t.Helper()
	t.Setenv(namesEnv, names)
}

func runChildScript(t *testing.T, script string, req request, choose func(string, int) (int, error)) (*testResult, []string, error) {
	t.Helper()
	setScript(t, script)
	var result *testResult
	var emitted []string
	err := withChild(helperBinary(t), 5*time.Second, func(p child) error {
		var runErr error
		result, runErr = p.run(req, choose, func(line string) { emitted = append(emitted, line) })
		return runErr
	})
	return result, emitted, err
}

func TestWithChildRejectsInvalidArguments(t *testing.T) {
	called := false
	fn := func(child) error { called = true; return nil }
	if err := withChild("", time.Second, fn); err == nil || !strings.Contains(err.Error(), "require a test binary") {
		t.Fatalf("empty binary = %v", err)
	}
	if err := withChild(helperBinary(t), -time.Nanosecond, fn); err == nil || !strings.Contains(err.Error(), "require a test binary") {
		t.Fatalf("negative timeout = %v", err)
	}
	missing := filepath.Join(t.TempDir(), "missing.test")
	if err := withChild(missing, time.Second, fn); err == nil || !strings.Contains(err.Error(), "start") {
		t.Fatalf("missing binary = %v", err)
	}
	if called {
		t.Fatal("callback ran for invalid child arguments")
	}
}

func TestNamesDiscoveryAndValidation(t *testing.T) {
	okCases := []struct {
		name  string
		names string
		want  []string
	}{
		{"sorts names", `["TestTwo","TestOne"]`, []string{"TestOne", "TestTwo"}},
		{"single name", `["Only"]`, []string{"Only"}},
	}
	for _, tc := range okCases {
		t.Run(tc.name, func(t *testing.T) {
			setScript(t, "ok")
			setNames(t, tc.names)
			var got []string
			err := withChild(helperBinary(t), 5*time.Second, func(p child) error {
				var e error
				got, e = p.names()
				return e
			})
			if err != nil {
				t.Fatalf("names: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("names = %v, want %v", got, tc.want)
			}
		})
	}

	badCases := []struct {
		name   string
		script string
		names  string
		want   string
	}{
		{"empty list", "ok", `[]`, "contains no tests"},
		{"null list", "ok", `null`, "contains no tests"},
		{"empty name", "ok", `["TestA",""]`, "invalid or duplicate"},
		{"reserved name", "ok", `["listtests"]`, "invalid or duplicate"},
		{"duplicate name", "ok", `["TestA","TestB","TestA"]`, "invalid or duplicate"},
		{"non-string name", "ok", `[1]`, "invalid Gosim metatest response"},
		{"invalid json", "bad-list-json", "", "invalid Gosim metatest response"},
		{"partial json", "partial-list-json", "", "invalid Gosim metatest response"},
		{"unknown field", "bad-list-field", "", "invalid Gosim metatest response"},
		{"trailing data", "bad-list-trailing", "", "trailing data after Gosim response"},
		{"exit before reply", "silent-exit", "", "simulator exited before replying"},
		{"stderr on exit", "stderr-exit", "", "simulator exited before replying: helper exploded"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			setScript(t, tc.script)
			if tc.names != "" {
				setNames(t, tc.names)
			}
			err := withChild(helperBinary(t), 5*time.Second, func(p child) error {
				_, e := p.names()
				return e
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("names error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestChildRunEmitsAndReturnsResult(t *testing.T) {
	unexpected := func(kind string, n int) (int, error) {
		return 0, fmt.Errorf("unexpected choose(%q, %d)", kind, n)
	}
	req := request{Test: defaultTest, Seed: 7, Remote: true}
	result, emitted, err := runChildScript(t, "emit-many", req, unexpected)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !slices.Equal(emitted, []string{"first", "second"}) {
		t.Fatalf("emitted = %v", emitted)
	}
	if result == nil || result.Failed == nil || *result.Failed || *result.Seed != req.Seed {
		t.Fatalf("result = %+v", result)
	}
}

func TestChildRunChooseExchangeAndErrors(t *testing.T) {
	setScript(t, "choose")
	req := request{Test: defaultTest, Seed: 8}
	var gotKind string
	var gotN int
	var result *testResult
	emitted := []string{}
	err := withChild(helperBinary(t), 5*time.Second, func(p child) error {
		var e error
		result, e = p.run(req, func(kind string, n int) (int, error) {
			gotKind, gotN = kind, n
			return 2, nil
		}, func(line string) { emitted = append(emitted, line) })
		return e
	})
	if err != nil {
		t.Fatalf("choose run: %v", err)
	}
	if gotKind != "task" || gotN != 3 || result == nil || *result.Failed {
		t.Fatalf("choose interaction: kind=%q n=%d result=%+v", gotKind, gotN, result)
	}
	if !slices.Equal(emitted, []string{"2"}) {
		t.Fatalf("emitted chosen value = %v", emitted)
	}

	sentinel := errors.New("no choice available")
	setScript(t, "choose")
	_, _, err = runChildScript(t, "choose", req, func(string, int) (int, error) { return 0, sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("choose error = %v, want sentinel", err)
	}
}

func TestChildRunWrongTestID(t *testing.T) {
	setScript(t, "ok")
	called := false
	err := withChild(helperBinary(t), 5*time.Second, func(p child) error {
		_, e := p.run(request{Test: "Missing", Seed: 1},
			func(string, int) (int, error) { called = true; return 0, nil },
			func(string) {})
		return e
	})
	if err == nil || !strings.Contains(err.Error(), `test "Missing" not found`) {
		t.Fatalf("wrong test id = %v", err)
	}
	if called {
		t.Fatal("chooser ran for an unknown test")
	}
}

func TestChildRunRejectsInvalidReplies(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{"stale seed", "wrong-seed", "inconsistent result"},
		{"missing seed", "missing-seed", "inconsistent result"},
		{"success with error text", "success-with-err", "inconsistent result"},
		{"exit before result", "silent-run", "simulator exited before replying"},
		{"stderr and exit", "stderr-run-exit", "simulator exited before replying: run failed loudly"},
		{"invalid json", "bad-run-json", "invalid Gosim metatest response"},
		{"partial json", "partial-run", "invalid Gosim metatest response"},
		{"unknown field", "unknown-field", "invalid Gosim metatest response"},
		{"trailing data", "trailing-run", "trailing data after Gosim response"},
		{"empty message", "empty-message", "expected exactly one Choose, Emit or Result message"},
		{"missing failed flag", "missing-failed", "expected exactly one Choose, Emit or Result message"},
		{"multiple message fields", "multiple-message", "expected exactly one Choose, Emit or Result message"},
		{"single huge emit", "emits-huge", "emitted data exceeded 1 MiB"},
		{"cumulative huge emits", "emit-cumulative", "emitted data exceeded 1 MiB"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := request{Test: defaultTest, Seed: 9}
			_, _, err := runChildScript(t, tc.script, req,
				func(string, int) (int, error) { return 0, nil })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestChildRunAcceptsFailureWithoutErr(t *testing.T) {
	req := request{Test: defaultTest, Seed: 9}
	result, _, err := runChildScript(t, "result-fail-no-err", req,
		func(string, int) (int, error) { return 0, nil })
	if err != nil {
		t.Fatalf("failure result: %v", err)
	}
	if result == nil || result.Failed == nil || !*result.Failed || *result.Seed != req.Seed {
		t.Fatalf("result = %+v", result)
	}
}
