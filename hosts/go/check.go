package host

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Check runs test through the native tear CLI and fails t on any nonzero exit.
// Set TEAR_BIN to the executable to use instead of tear on PATH. Pass individual
// tear test arguments, for example Check(t, model, "--runs", "20", "--fixed").
// Check owns host and test selection and uses the human report (use --out for JSON).
//
// Tear re-executes the Go test binary for discovery and execution. Keep setup
// repeatable, give each model its own test or subtest, and create trial state in
// Open. To reproduce a failure, run the printed TEAR_REPLAY=tpbt1_… go test
// command. The token replaces exploration flags, not the bug or concurrency mode.
func Check(t *testing.T, test Test, flags ...string) {
	t.Helper()
	// Go matches slash-separated subtest names one regexp at a time.
	run := "^" + strings.ReplaceAll(regexp.QuoteMeta(t.Name()), "/", "$/^") + "$"
	const marker = "tear-go-check-host"
	if a := os.Args; len(a) == 6 && a[1] == "-test.run" && a[3] == "--" && a[4] == marker {
		// -test.run also executes ancestors. They must neither claim the
		// channel nor start another runner, even if they use the same ID.
		if a[2] != run || a[5] != test.ID {
			return
		}
		hasChannel := os.Getenv("TEAR_CHANNEL_FDS") == "3,4"
		if runtime.GOOS == "windows" {
			hasChannel = os.Getenv("TEAR_CHANNEL_ADDR") != ""
		}
		if !hasChannel {
			t.Fatal("host.Check: re-executed test needs Tear's private host channel")
		}
		if err := Serve(test); err != nil {
			t.Fatal(err)
		}
		return
	}

	if _, err := describe([]Test{test}); err != nil {
		t.Fatal(err)
	}
	options, err := checkFlags(flags, os.Getenv("TEAR_REPLAY"))
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("host.Check: locate Go test binary: ", err)
	}
	host := quoteCheckWord(binary) + " -test.run " + quoteCheckWord(run) + " -- " + marker + " " + quoteCheckWord(test.ID)
	args := append([]string{"test", "--host", host, "--test=" + test.ID}, options...)
	cli := os.Getenv("TEAR_BIN")
	if cli == "" {
		cli = "tear"
	}
	cmd := exec.Command(cli, args...)
	// Only the CLI attaches a channel, and only to its host child. Never
	// consume or mutate the calling test process's environment or descriptors.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "TEAR_CHANNEL_FDS", "TEAR_CHANNEL_ADDR", "TEAR_LINK_PORT", "TEAR_SOCKET", "TEAR_SOCKET_TOKEN", "TEAR_REPLAY":
			return true
		}
		return false
	})
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.Process == nil {
		t.Fatalf("host.Check: start tear (set TEAR_BIN or put tear on PATH): %v", err)
	}
	report := checkReport(out, host, run)
	if err != nil {
		t.Fatalf("host.Check: tear test: %v\n%s", err, report)
	}
	t.Log(report)
}

// Keep positional targets and alternate host commands out of Check. In replay
// mode the CLI rejects exploration options, including their --key=value forms.
func checkFlags(flags []string, replay string) ([]string, error) {
	var args []string
	for len(flags) > 0 {
		arg := flags[0]
		flags = flags[1:]
		name, _, inline := strings.Cut(arg, "=")
		value, explore := false, false
		switch name {
		case "--runs", "--seed", "--seeds", "--max-steps", "--time", "--weight", "--schedule",
			"--quiet-runs", "--max-trials", "--max-stalls", "--replay", "--shrink":
			value, explore = true, true
		case "--keep-going", "--no-shrink":
			explore = true
		case "--bug-name", "--masks", "--conditions", "--jobs", "--record", "--out":
			value = true
		case "--concurrency":
			value = len(flags) > 0 && !strings.HasPrefix(flags[0], "-")
		case "--plant-bug", "--fixed", "--twice", "--host-stderr", "--no-namespaces", "--no-build", "--progress":
		default:
			return nil, fmt.Errorf("host.Check: unsupported tear test argument %q", arg)
		}
		if value && !inline {
			if len(flags) == 0 || strings.HasPrefix(flags[0], "-") {
				return nil, fmt.Errorf("host.Check: missing value for %s", name)
			}
			arg += "=" + flags[0]
			flags = flags[1:]
		}
		if replay == "" || !explore {
			args = append(args, arg)
		}
	}
	if replay != "" {
		args = append(args, "--replay="+replay)
	}
	return args, nil
}

// Tear splits --host with POSIX quoting, without running a shell.
func quoteCheckWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Replace the CLI's references to a temporary test binary that go test deletes.
func checkReport(out []byte, host, run string) string {
	report := strings.TrimSpace(string(out))
	report = strings.ReplaceAll(report, " (--host "+quoteCheckWord(host)+")", "")
	if !strings.Contains(report, " --replay tpbt1_") {
		return report
	}
	env := ""
	if cli := os.Getenv("TEAR_BIN"); cli != "" {
		env = "TEAR_BIN=" + quoteCheckWord(cli) + " "
	}
	goTest := " go test -count=1 -run " + quoteCheckWord(run)
	if dir, err := os.Getwd(); err == nil {
		goTest += " " + quoteCheckWord(dir)
	}
	command := regexp.MustCompile(`tear test --host .* --replay tpbt1_[\w-]+`)
	return command.ReplaceAllStringFunc(report, func(match string) string {
		token := match[strings.LastIndexByte(match, ' ')+1:]
		return env + "TEAR_REPLAY=" + token + goTest
	})
}
