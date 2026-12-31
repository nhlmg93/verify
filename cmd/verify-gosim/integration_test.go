package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The integration script builds the three real binaries separately so that
// ordinary go test remains offline and does not require Gosim's Go toolchain.
type simulationReport struct {
	Status                                   string
	Passed                                   int
	Identical, ReproducedFailure, StaleToken bool
	Failure                                  struct {
		Kind         struct{ Message, Name string }
		ReplayToken  string
		ShrinkTrials int
		Steps        []struct {
			Step      json.RawMessage
			Schedules map[string]struct{ Decisions []struct{ Pick int } }
		}
	}
}

func (r simulationReport) deviations(t *testing.T) int {
	t.Helper()
	if len(r.Failure.Steps) != 1 {
		t.Fatalf("want one simulated action: %+v", r)
	}
	count := 0
	for _, d := range r.Failure.Steps[0].Schedules["runtime:app"].Decisions {
		if d.Pick != 0 {
			count++
		}
	}
	return count
}

func TestGosimInTear(t *testing.T) {
	binary := os.Getenv("VERIFY_GOSIM_TESTBIN")
	if binary == "" {
		t.Skip("run bash hosts/go/gosim/check.sh to build the translated test binary")
	}
	cli, adapter := os.Getenv("TEAR_BIN"), os.Getenv("VERIFY_GOSIM_ADAPTER")
	if cli == "" || adapter == "" {
		t.Fatal("missing TEAR_BIN or VERIFY_GOSIM_ADAPTER")
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	serve := quote(adapter) + " serve -bin " + quote(binary)
	run := func(host, test string, code int, flags ...string) simulationReport {
		t.Helper()
		args := []string{"test", "--host", host, "--test", test, "--json"}
		cmd := exec.Command(cli, append(args, flags...)...)
		cmd.Stderr = os.Stderr
		body, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%s: expected %d, got %v\n%s", cmd, code, err, body)
		}
		var report simulationReport
		if err := json.Unmarshal(body, &report); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		return report
	}
	const stale = "TestStaleUpdate"
	baseline := run(serve, stale, 0, "--plant-bug", "--seed", "2", "--runs", "15")
	if baseline.Passed != 15 {
		t.Fatalf("default execution: %+v", baseline)
	}
	generated := filepath.Join(t.TempDir(), "generated")
	if out, err := exec.Command("go", "build", "-o", generated, "./testdata/generated").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for name, host := range map[string]string{"plain": serve, "generated": quote(generated) + " " + quote(binary)} {
		t.Run(name, func(t *testing.T) {
			flags := []string{"--plant-bug", "--schedule", "random", "--seed", "2", "--runs", "15"}
			raw := run(host, stale, 1, append(flags, "--no-shrink")...)
			reduced := run(host, stale, 1, flags...)
			failure := reduced.Failure
			if !strings.Contains(failure.Kind.Message, "stale update") || failure.Kind.Name != raw.Failure.Kind.Name || failure.ShrinkTrials == 0 || !strings.HasPrefix(failure.ReplayToken, "tpbt1_") {
				t.Fatalf("unexpected failure: %+v", failure)
			}
			before, after := raw.deviations(t), reduced.deviations(t)
			if after < 1 || after >= before {
				t.Fatalf("expected schedule reduction, got %d -> %d", before, after)
			}
			t.Logf("non-default decisions: %d -> %d; inputs: %s -> %s", before, after, raw.Failure.Steps[0].Step, failure.Steps[0].Step)
			if name == "generated" && (string(failure.Steps[0].Step) != "2" || string(raw.Failure.Steps[0].Step) == "2") {
				t.Fatalf("input did not shrink to 2: %+v", failure)
			}
			replay := run(host, stale, 1, "--plant-bug", "--replay", failure.ReplayToken, "--twice")
			if !replay.Identical || !replay.ReproducedFailure || replay.StaleToken || replay.Failure.Kind != failure.Kind {
				t.Fatalf("replay mismatch: %+v", replay)
			}
			fixed := run(host, stale, 0, "--fixed", "--replay", failure.ReplayToken, "--twice")
			if !fixed.Identical || fixed.ReproducedFailure || fixed.StaleToken || fixed.Status != "pass" {
				t.Fatalf("fixed replay: %+v", fixed)
			}
		})
	}
	for _, strategy := range []string{"random", "pct"} {
		f := run(serve, stale, 0, "--fixed", "--schedule", strategy, "--runs", "30")
		if f.Passed != 30 {
			t.Fatalf("fixed %s batch: %+v", strategy, f)
		}
	}
	for _, name := range []string{"TestGosimVirtualTime", "TestReadySelect", "TestGosimVirtualNet", "TestGosimVirtualDiskCrashStates"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			batch := run(serve, name, 0, "--fixed", "--schedule", "random", "--seed", "1", "--runs", "8", "--record", dir)
			if batch.Passed != 8 {
				t.Fatalf("virtual simulation: %+v", batch)
			}
			data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var recording struct {
				ReplayToken string
				Steps       []struct {
					Reply struct {
						Emitted []string
						Choices map[string]int
					}
				}
			}
			if err := json.Unmarshal(data, &recording); err != nil || recording.ReplayToken == "" || len(recording.Steps) != 1 {
				t.Fatalf("no recorded execution: %v %+v", err, recording)
			}
			if name == "TestReadySelect" && (recording.Steps[0].Reply.Choices["select"] == 0 || len(recording.Steps[0].Reply.Emitted) != 1) {
				t.Fatalf("select not recorded: %+v", recording)
			}
			if name == "TestGosimVirtualNet" && strings.Join(recording.Steps[0].Reply.Emitted, ",") != "restored simulated link" {
				t.Fatalf("fault not exercised: %+v", recording)
			}
			again := run(serve, name, 0, "--fixed", "--replay", recording.ReplayToken, "--twice")
			if !again.Identical || again.Status != "pass" || again.StaleToken {
				t.Fatalf("unstable replay: %+v", again)
			}
		})
	}
}
