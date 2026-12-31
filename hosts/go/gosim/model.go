package gosim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/gen"
)

// Config runs one translated test in a fresh simulated world. Timeout is a
// wall-clock guard (default 8s), distinct from Gosim's simulated clock.
type Config struct {
	Binary   string
	TestName string
	Timeout  time.Duration
	// Env is passed to the simulated code, not the native child process.
	// VERIFY_SEED, VERIFY_PLANT_BUG and VERIFY_INPUT are reserved.
	Env []string
}

// Result describes an execution. Counts are decisions, not all goroutines.
// A nonempty Failure names a simulated test failure; a protocol error is
// returned separately by Run. Emitted contains gosimruntime.Emit messages.
type Result struct {
	Choices map[string]int `json:"choices"`
	Emitted []string       `json:"emitted,omitempty"`
	Failure string         `json:"failure,omitempty"`
	Message string         `json:"message,omitempty"`
}

// Run executes the simulation using the current host scheduler. Use this in
// an App.Handle to combine generated input with schedule exploration. Input
// is serialized to VERIFY_INPUT as JSON. No live Go objects cross processes.
func (c Config) Run(ctx *host.Context, input any) (Result, error) {
	var result Result
	if ctx == nil || ctx.Scheduler == nil || c.TestName == "" {
		return result, fmt.Errorf("gosim: missing trial scheduler or test name")
	}
	data, err := json.Marshal(input)
	if err != nil {
		return result, fmt.Errorf("gosim: encode input: %w", err)
	}
	for _, entry := range c.Env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" || strings.ContainsRune(entry, 0) || key == "VERIFY_SEED" || key == "VERIFY_INPUT" || key == "VERIFY_PLANT_BUG" {
			return result, fmt.Errorf("gosim: invalid or reserved environment key %q", key)
		}
	}
	bug := "0"
	if ctx.Bug != "" {
		bug = "1"
	}
	env := append([]string(nil), c.Env...)
	env = append(env, "VERIFY_SEED="+strconv.FormatUint(ctx.Seed, 10), "VERIFY_INPUT="+string(data), "VERIFY_PLANT_BUG="+bug)
	req := request{Test: c.TestName, Seed: int64(ctx.Seed), ExtraEnv: env, Remote: true}
	result.Choices = make(map[string]int)
	picks := chooser{scheduler: ctx.Scheduler, rng: rand.New(ctx.NewRNG()), counts: result.Choices}
	err = withChild(c.Binary, c.Timeout, func(child child) error {
		actual, e := child.run(req, picks.choose, func(line string) { result.Emitted = append(result.Emitted, line) })
		if e != nil {
			return e
		}
		if *actual.Failed {
			result.Failure, result.Message = failureDetails(actual)
		} else if bytes.Contains(actual.LogOutput, []byte("\n--- SKIP: "+c.TestName+" ")) {
			return fmt.Errorf("gosim: test %q was skipped, not verified", c.TestName)
		}
		return nil
	})
	return result, err
}

// Failures at separate assertions in one test must not shrink into each other.
// Do not include the observed value or simulated clock in the identity.
func failureDetails(r *testResult) (string, string) {
	var fallbackName, fallbackMessage string
	for _, b := range bytes.Split(r.LogOutput, []byte{'\n'}) {
		var line struct {
			Level, Msg, Method string
			Source             struct {
				File string
				Line int
			}
		}
		if len(b) == 0 || b[0] != '{' {
			continue
		}
		if json.Unmarshal(b, &line) == nil && line.Level == "ERROR" && line.Source.File != "" && line.Source.Line > 0 {
			// The translator builds with -trimpath. Retain its package name:
			// different packages often have tests at the same filename and line.
			file := strings.TrimPrefix(filepath.ToSlash(line.Source.File), "translated/")
			if filepath.IsAbs(file) {
				file = filepath.Base(file)
			}
			name := fmt.Sprintf("gosim:%s:%d", file, line.Source.Line)
			// A user's slog.Error is not necessarily the assertion that failed.
			switch line.Method {
			case "t.Fatal", "t.Fatalf", "t.Error", "t.Errorf":
				return name, line.Msg
			}
			if fallbackName == "" {
				fallbackName, fallbackMessage = name, line.Msg
			}
		}
	}
	if fallbackName != "" {
		return fallbackName, fallbackMessage
	}
	kind := strings.SplitN(r.Err, "\n", 2)[0]
	if kind == "" || len(kind) > 128 {
		kind = "failed"
	}
	msg := strings.TrimSpace(string(r.LogOutput))
	if msg == "" {
		msg = kind
	}
	if len(msg) > 4096 {
		msg = strings.ToValidUTF8(msg[:4096], "�") + "…"
	}
	return "gosim:" + kind, msg
}

// Model exposes the whole simulated Go test as one Tear action. Scheduling
// decisions within that action are explored and shrunk by the Rust engine.
func (c Config) Model() host.Test {
	return c.model(host.Exact(c.TestName), false)
}

// ModelWithInput lets Tear generate and shrink a JSON input together with
// the simulated schedule. The test reads os.Getenv("VERIFY_INPUT").
func (c Config) ModelWithInput(input gen.Descriptor) host.Test {
	return c.model(host.Generated(c.TestName, input), true)
}

func (c Config) model(choice host.Choice, generated bool) host.Test {
	return host.Test{ID: c.TestName, Hosts: []string{"simulation"}, MaxSteps: 1, Bug: "gosim", Open: func(ctx *host.Context) (*host.Trial, error) {
		var last *Result
		return &host.Trial{
			Apps: map[string]host.App{"simulation": {
				Handle: host.Handle(func(input json.RawMessage) (Result, error) {
					if !generated {
						input = nil
					}
					r, err := c.Run(ctx, input)
					if err == nil {
						last = &r
					}
					return r, err
				}),
				Observe: func() any { return last },
			}},
			Choices: func(*host.World) ([]host.Choice, error) {
				if last != nil {
					return nil, nil
				}
				return []host.Choice{choice}, nil
			},
			Act: func(w *host.World, action json.RawMessage) error { return w.Send("simulation", action) },
			Check: func(w *host.World) error {
				if last == nil {
					return nil
				}
				for _, line := range last.Emitted {
					if err := w.Emit("gosim", line); err != nil {
						return err
					}
				}
				return host.Assert(last.Failure == "", last.Failure, last.Message)
			},
		}, nil
	}}
}

// Tests discovers every test in a Gosim build-tests binary. Serve the result
// with host.Serve or choose individual models with the Tear CLI's --test.
func Tests(binary string, timeout time.Duration) ([]host.Test, error) {
	var tests []host.Test
	err := withChild(binary, timeout, func(p child) error {
		names, err := p.names()
		if err != nil {
			return err
		}
		for _, name := range names {
			tests = append(tests, Config{Binary: binary, TestName: name, Timeout: timeout}.Model())
		}
		return nil
	})
	return tests, err
}
