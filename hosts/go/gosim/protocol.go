// Package gosim connects Tear host v4 to a translated Gosim test binary.
// It drives the remote chooser of github.com/chucklehead-dev/gosim, not the
// host process's Go runtime. Build the test binary with verify-gosim build.
package gosim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Version pins the JSON lines protocol in gosimruntime/{choose,testmain}.go.
// The process boundary keeps the translator's dependencies out of Go hosts.
const Version = "v0.0.0-20261105185245-cc2b817ef945"

const (
	defaultTimeout  = 8 * time.Second
	maxLineBytes    = 16 << 20
	maxEmittedBytes = 1 << 20
)

type request struct {
	Test     string
	Seed     int64
	ExtraEnv []string
	Remote   bool
}

type message struct {
	Choose *struct {
		Kind string
		N    int
	}
	Emit   *string
	Result *testResult
}

type testResult struct {
	Failed    *bool
	LogOutput []byte
	Err       string
	Seed      *int64
	Checksum  []byte
}

type child struct {
	input  *json.Encoder
	output *bufio.Scanner
}

func (p child) read(dest any) error {
	if !p.output.Scan() {
		if err := p.output.Err(); err != nil {
			return fmt.Errorf("read simulation response: %w", err)
		}
		return errors.New("simulator exited before replying")
	}
	dec := json.NewDecoder(bytes.NewReader(p.output.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil {
		return fmt.Errorf("invalid Gosim metatest response: %w", err)
	}
	if len(bytes.TrimSpace(p.output.Bytes()[dec.InputOffset():])) != 0 {
		return errors.New("trailing data after Gosim response")
	}
	return nil
}

// The metatest loop normally lives forever. Use a fresh worker per execution,
// so crashes, globals and cancelled shrink attempts cannot leak into other runs.
func withChild(binary string, timeout time.Duration, fn func(child) error) (err error) {
	if timeout < 0 || binary == "" {
		return errors.New("gosim: require a test binary and nonnegative timeout")
	}
	if timeout == 0 {
		timeout = defaultTimeout
	}
	path, err := filepath.Abs(binary)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-metatest")
	var stderr diagnostic
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer out.Close()
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("gosim: start %q: %w", binary, err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if ctx.Err() != nil {
			err = fmt.Errorf("gosim: simulation exceeded %s: %w", timeout, ctx.Err())
		}
		if err != nil && stderr.buf.Len() > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.buf.String()))
		}
	}()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), maxLineBytes)
	return fn(child{json.NewEncoder(in), scanner})
}

// Do not embed bytes.Buffer: its promoted ReadFrom bypasses Write's cap.
type diagnostic struct{ buf bytes.Buffer }

func (d *diagnostic) Write(p []byte) (int, error) {
	if room := 8192 - d.buf.Len(); room > 0 {
		_, _ = d.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (p child) names() ([]string, error) {
	if err := p.input.Encode(request{Test: "listtests"}); err != nil {
		return nil, err
	}
	var names []string
	if err := p.read(&names); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errors.New("gosim: binary contains no tests")
	}
	slices.Sort(names)
	for i, name := range names {
		if name == "" || name == "listtests" || (i > 0 && names[i-1] == name) {
			return nil, fmt.Errorf("gosim: invalid or duplicate test %q", name)
		}
	}
	return names, nil
}

func (p child) run(req request, choose func(string, int) (int, error), emit func(string)) (*testResult, error) {
	names, err := p.names()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(names, req.Test) {
		return nil, fmt.Errorf("gosim: test %q not found", req.Test)
	}
	if err := p.input.Encode(req); err != nil {
		return nil, err
	}
	emitted := 0
	for {
		var m message
		if err := p.read(&m); err != nil {
			return nil, err
		}
		switch {
		case m.Choose != nil && m.Emit == nil && m.Result == nil:
			v, err := choose(m.Choose.Kind, m.Choose.N)
			if err != nil {
				return nil, err
			}
			if err := p.input.Encode(struct{ Value int }{v}); err != nil {
				return nil, err
			}
		case m.Emit != nil && m.Choose == nil && m.Result == nil:
			emitted += len(*m.Emit) + 1
			if emitted > maxEmittedBytes {
				return nil, errors.New("gosim: emitted data exceeded 1 MiB")
			}
			emit(*m.Emit)
		case m.Result != nil && m.Choose == nil && m.Emit == nil && m.Result.Failed != nil:
			if m.Result.Seed == nil || *m.Result.Seed != req.Seed || (!*m.Result.Failed && m.Result.Err != "") {
				return nil, fmt.Errorf("gosim: inconsistent result for %q: %s", req.Test, m.Result.Err)
			}
			return m.Result, nil
		default:
			return nil, errors.New("gosim: expected exactly one Choose, Emit or Result message")
		}
	}
}
