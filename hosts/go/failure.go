package host

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"
	"strings"

	"github.com/nhlmg93/verify/hosts/go/internal/wire"
)

// Failure is a named assertion. Keep the name stable across shrink attempts.
type Failure wire.Failure

func (f *Failure) Error() string { return f.Message }

// Assert returns nil on success or a named failure the runner can shrink.
func Assert(ok bool, name, message string) error {
	if ok {
		return nil
	}
	return &Failure{Name: name, Message: message}
}

// Equal compares two JSON values and includes both in the failure report.
func Equal(name string, expected, observed any) error {
	a, err := wire.Marshal(expected)
	if err != nil {
		return err
	}
	b, err := wire.Marshal(observed)
	if err != nil {
		return err
	}
	if bytes.Equal(a, b) {
		return nil
	}
	// Object key order is immaterial. Avoid float64 rounding on uint64 IDs.
	var left, right any
	for _, item := range []struct {
		data []byte
		dst  *any
	}{{a, &left}, {b, &right}} {
		dec := json.NewDecoder(bytes.NewReader(item.data))
		dec.UseNumber()
		if err := dec.Decode(item.dst); err != nil {
			return err
		}
	}
	if reflect.DeepEqual(left, right) {
		return nil
	}
	return &Failure{Name: name, Message: fmt.Sprintf("expected %s, observed %s", a, b), Expected: a, Observed: b}
}

// KnownBug marks a recognized failure for Tear's --masks policy.
func KnownBug(name string, issue ...string) error {
	f := &Failure{Name: name, KnownBug: true, Message: "known bug: " + name}
	if len(issue) > 0 {
		f.Issue = issue[0]
	}
	return f
}

type hookError struct{ kind, message, stack string }

func (e *hookError) Error() string { return e.message }

func problem(kind, format string, args ...any) error {
	return &hookError{kind: kind, message: fmt.Sprintf(format, args...)}
}

func failureReply(err error) *wire.HostError {
	if err == nil {
		return nil
	}
	e := &wire.HostError{Kind: "defect", Message: strings.ToValidUTF8(err.Error(), "�")}
	var assertion *Failure
	var hook *hookError
	if errors.As(err, &assertion) {
		f := wire.Failure(*assertion)
		f.Message = e.Message
		e.Kind, e.Failure = "assert", &f
	} else if errors.As(err, &hook) {
		e.Kind, e.Stack = hook.kind, hook.stack
	}
	return e
}

// A panic in user code fails the trial without bringing down the warm host.
func guard(fn func() error) (err error) {
	returned := false
	defer func() {
		if !returned {
			p := recover()
			err = &hookError{kind: "defect", message: fmt.Sprintf("host callback panic: %v", p), stack: string(debug.Stack())}
		}
	}()
	err = fn()
	returned = true
	return err
}
