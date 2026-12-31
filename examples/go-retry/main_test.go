package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func TestRetryWithTear(t *testing.T) {
	tear := os.Getenv("TEAR_BIN")
	if tear == "" {
		tear = filepath.Join("..", "..", "target", "debug", "tear")
		if _, err := os.Stat(tear); os.IsNotExist(err) {
			t.Skip("build tear-cli or set TEAR_BIN to run the CLI test")
		}
	}
	binary := filepath.Join(t.TempDir(), "go-retry")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build go-retry: %v\n%s", err, out)
	}
	type report struct {
		Status    string
		Identical bool
		Failure   struct {
			Kind          struct{ Name string }
			ReplayToken   string
			UnshrunkSteps int
			Steps         []struct{ Step retryAction }
		}
	}
	run := func(exitCode int, flags ...string) report {
		t.Helper()
		args := []string{"test", "--host", strconv.Quote(binary), "--test", retryTest.ID, "--json"}
		cmd := exec.Command(tear, append(args, flags...)...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitCode {
			t.Fatalf("%s: %v, want exit %d\n%s", cmd, err, exitCode, out)
		}
		var r report
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, out)
		}
		return r
	}

	found := run(1, "--plant-bug", "--seed", "1", "--runs", "1").Failure
	want := []retryAction{{Op: "RetryAfter", MS: 1}, {Op: "Cancel"}, {Op: "Advance", MS: 1}}
	if found.Kind.Name != "retry-status" || found.UnshrunkSteps <= len(want) || len(found.Steps) != len(want) {
		t.Fatalf("expected a shrunk retry-status failure, got %+v", found)
	}
	for i, action := range want {
		if got := found.Steps[i].Step; got != action {
			t.Fatalf("step %d: got %+v, want %+v", i+1, got, action)
		}
	}

	record := t.TempDir()
	again := run(1, "--plant-bug", "--replay", found.ReplayToken, "--twice", "--record", record)
	if !again.Identical || again.Failure.Kind.Name != found.Kind.Name {
		t.Fatalf("replay did not reproduce the same failure twice: %+v", again)
	}
	data, err := os.ReadFile(filepath.Join(record, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Steps []struct {
			State    retryModel
			Snapshot struct{ Host retryStatus }
		}
	}
	if err := json.Unmarshal(data, &manifest); err != nil || len(manifest.Steps) != len(want) {
		t.Fatalf("unexpected recording: %v\n%s", err, data)
	}
	deadline := manifest.Steps[0].State.DeadlineNS
	last := manifest.Steps[len(manifest.Steps)-1]
	if deadline == 0 || last.State.Retries != 0 || last.Snapshot.Host != (retryStatus{Retries: 1, LastRetryNS: deadline}) {
		t.Fatalf("expected a retry despite cancellation at %d, got %+v", deadline, last)
	}

	fixed := run(0, "--fixed", "--replay", found.ReplayToken, "--twice")
	if fixed.Status != "pass" || !fixed.Identical {
		t.Fatalf("fixed replay: %+v", fixed)
	}
	run(0, "--fixed", "--seed", "1", "--runs", "50")
}
