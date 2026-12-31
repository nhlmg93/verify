package host_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	host "github.com/nhlmg93/verify/hosts/go"
)

func localCheckCLI(t *testing.T) string {
	t.Helper()
	if cli := os.Getenv("TEAR_BIN"); cli != "" {
		return cli
	}
	path, err := exec.LookPath(filepath.Join("..", "..", "target", "debug", "tear"))
	if err != nil {
		t.Skip("build the local CLI with cargo build -p tear-cli or set TEAR_BIN")
	}
	return path
}

// Run normally as a pair of parallel checks. TestCheckFailureAndReplay also
// selects just the second subtest in a subprocess so it can observe t.Fatal.
func TestCheckCounter(t *testing.T) {
	variant := "--fixed"
	if os.Getenv("GO_TEAR_CHECK_PLANT") == "1" {
		variant = "--plant-bug"
	}
	// Exercise PATH lookup with the local build, never an installed CLI.
	if os.Getenv("TEAR_BIN") == "" {
		cli, err := filepath.Abs(localCheckCLI(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", filepath.Dir(cli)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if os.Getenv("TEAR_SOCKET") == "unused" {
		if os.Getenv("TEAR_CHANNEL_FDS") != "not-a-channel" {
			t.Fatal("inherited the caller's socket in the host subprocess")
		}
		t.Cleanup(func() {
			if os.Getenv("TEAR_CHANNEL_FDS") != "not-a-channel" || os.Getenv("TEAR_SOCKET") != "unused" {
				t.Error("Check consumed the caller's channel environment")
			}
		})
	}
	model := counterTest()
	model.ID = "counter's $total"
	t.Run("other", func(t *testing.T) {
		t.Parallel()
		host.Check(t, model, "--fixed", "--runs=1")
		t.Run("nested", func(t *testing.T) {
			// Re-execution passes the ancestor Check before reaching this one.
			host.Check(t, echoTest(nil), "--runs=1")
		})
	})
	t.Run("O'Brien.+/[a|b]", func(t *testing.T) {
		t.Parallel()
		host.Check(t, model, variant, "--runs", "3", "--seed=7", "--schedule", "random")
	})
}

func TestCheckFailureAndReplay(t *testing.T) {
	cli := localCheckCLI(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const run = `^TestCheckCounter$/^O'Brien\.\+$/^\[a\|b\]$`
	check := func(plant, token string) string {
		t.Helper()
		cmd := exec.Command(binary, "-test.v", "-test.run", run, "-test.timeout=30s")
		cmd.Env = append(os.Environ(), "TEAR_BIN="+cli, "GO_TEAR_CHECK_PLANT="+plant, "TEAR_REPLAY="+token,
			"TEAR_CHANNEL_FDS=not-a-channel", "TEAR_CHANNEL_ADDR=invalid", "TEAR_SOCKET=unused")
		out, err := cmd.CombinedOutput()
		report := string(out)
		if plant == "1" {
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(report, "assert:total-agrees") {
				t.Fatalf("expected planted assertion to fail go test, got %v:\n%s", err, report)
			}
		} else if err != nil || !strings.Contains(report, "PASS test counter's $total") {
			t.Fatalf("fixed check: %v\n%s", err, report)
		}
		return report
	}

	failed := check("1", "")
	match := regexp.MustCompile(`TEAR_REPLAY=(tpbt1_[\w-]+) go test -count=1 -run `).FindStringSubmatch(failed)
	if match == nil || !strings.Contains(failed, `-run '^TestCheckCounter$/^O'\''Brien\.\+$/^\[a\|b\]$'`) || strings.Contains(failed, "--host ") {
		t.Fatalf("missing reusable Go replay command:\n%s", failed)
	}
	token := match[1]
	if replay := check("1", token); !strings.Contains(replay, "reproduced the failure") || !strings.Contains(replay, token) {
		t.Fatalf("did not replay the planted failure:\n%s", replay)
	}
	if fixed := check("0", token); !strings.Contains(fixed, " replay ") {
		t.Fatalf("did not replay the same token against the fix:\n%s", fixed)
	}
	if fixed := check("0", ""); !strings.Contains(fixed, "3/3 passed") {
		t.Fatalf("did not run the requested trials:\n%s", fixed)
	}
}
