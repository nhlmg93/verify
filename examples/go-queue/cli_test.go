package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nhlmg93/verify/hosts/go"
)

func queueCLI(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("TEAR_BIN"); path != "" {
		return path
	}
	cli := filepath.Join("..", "..", "target", "debug", "tear")
	if _, err := os.Stat(cli); os.IsNotExist(err) {
		t.Skip("build tear-cli or set TEAR_BIN to run the queue integration tests")
	}
	return cli
}

// This is the regular `go test` route. No separately built Go host is needed.
func TestQueueProperty(t *testing.T) {
	t.Setenv("TEAR_BIN", queueCLI(t))
	host.Check(t, queueTest, "--fixed", "--concurrency", "2", "--schedule", "random", "--runs", "20")
}

// Exercise the standalone host, including recovery of a non-default scheduling
// decision from a shrinker's token and the recording consumed by the viewer.
func TestQueueWithTear(t *testing.T) {
	cli := queueCLI(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "go-queue")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	type report struct {
		Status            string
		Identical         bool
		ReproducedFailure bool
		ReplayToken       string
		Failure           struct {
			ReplayToken   string
			UnshrunkSteps int
			Kind          struct{ Name string }
			Steps         []struct{ Reply json.RawMessage }
		}
	}
	run := func(code int, args ...string) report {
		t.Helper()
		cmd := exec.Command(cli, append(args, "--json")...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%s: %v, want exit %d\n%s", cmd, err, code, out)
		}
		var doc report
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, out)
		}
		return doc
	}
	test := func(code int, flags ...string) report {
		t.Helper()
		return run(code, append([]string{"test", "--host", strconv.Quote(bin), "--test", queueTest.ID, "--concurrency", "2"}, flags...)...)
	}
	test(0, "--plant-bug", "--seed", "1", "--runs", "20") // ordinary order cannot expose this defect
	for _, strategy := range []string{"random", "pct"} {
		found := test(1, "--plant-bug", "--seed", "1", "--runs", "20", "--schedule", strategy).Failure
		if found.Kind.Name != "duplicate-claim" || found.UnshrunkSteps <= 2 || len(found.Steps) != 2 || string(found.Steps[1].Reply) != "[1,1]" {
			t.Fatalf("%s: missing shrunk race: %+v", strategy, found)
		}
		rec := filepath.Join(dir, strategy)
		again := test(1, "--plant-bug", "--replay", found.ReplayToken, "--twice", "--record", rec)
		if !again.Identical || !again.ReproducedFailure || again.Failure.Kind.Name != found.Kind.Name {
			t.Fatalf("non-repeatable %s replay: %+v", strategy, again)
		}
		info := run(0, "view", rec, "--info")
		if info.Status != "fail" || info.ReplayToken != found.ReplayToken {
			t.Fatalf("wrong recording: %+v", info)
		}
		if f, err := os.Stat(filepath.Join(rec, "index.html")); err != nil || f.Size() == 0 {
			t.Fatal("missing offline viewer")
		}
		fixed := test(0, "--fixed", "--replay", found.ReplayToken, "--twice")
		if !fixed.Identical || fixed.Status != "pass" {
			t.Fatalf("fix did not replay: %+v", fixed)
		}
		test(0, "--fixed", "--seed", "1", "--runs", "50", "--schedule", strategy)
	}
}
