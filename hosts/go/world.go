package host

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/nhlmg93/verify/hosts/go/internal/wire"
)

// Call describes a live request to a service declared on Test.Services.
type Call = wire.Call

// Event records an observation made during the current step.
type Event = wire.Event

// Sent identifies an app action. Reply receives these in send order.
type Sent struct {
	ID, Host string
	Step     int
	Action   json.RawMessage
}

type pendingSend struct {
	Sent
	index  int
	result json.RawMessage
}

// World is valid only inside the current model hook. Treat the call and
// snapshot data as read-only. Step is zero at open and one-based afterwards.
type World struct {
	*Context
	Step      int
	Calls     []Call
	Snapshots map[string]json.RawMessage
	Events    []Event
	trial     *session
	mode      string
	index     int
	err       error
}

func (w *World) recordError(err error) error {
	if w.err == nil {
		w.err = err
	}
	return w.err
}

// Emit adds a named JSON event to the recording and current step.
func (w *World) Emit(name string, data any) error {
	raw, err := wire.Marshal(data)
	if err != nil {
		return w.recordError(err)
	}
	w.Events = append(w.Events, Event{Node: w.trial.node, Name: name, TimeNS: w.Clock.NowNS(), Data: raw})
	w.trial.events = w.Events
	return nil
}

// Collect records a distinct coverage tag in Check. The default category is events.
func (w *World) Collect(tag string, category ...string) error {
	if w.mode != "check" || len(category) > 1 {
		return w.recordError(fmt.Errorf("host: Collect requires Check and at most one category"))
	}
	if tag == "" || len(tag) > 1024 || !utf8.ValidString(tag) {
		return w.recordError(fmt.Errorf("host: Collect tag must be 1..1024 UTF-8 bytes"))
	}
	if len(category) > 0 && (category[0] == "" || len(category[0]) > 256 || !utf8.ValidString(category[0])) {
		return w.recordError(fmt.Errorf("host: Collect category must be 1..256 UTF-8 bytes"))
	}
	label := wire.Label{Tag: tag}
	if len(category) > 0 && category[0] != "events" {
		label.Category = category[0]
	}
	if !slices.Contains(w.trial.labels, label) {
		if len(w.trial.labels) >= 64 {
			return w.recordError(fmt.Errorf("host: Collect exceeded 64 distinct labels in one check"))
		}
		w.trial.labels = append(w.trial.labels, label)
	}
	return nil
}

// Send queues an action for a named local app. All sends must precede
// environment or service commands. Only Act can enqueue work.
func (w *World) Send(name string, action any) error {
	t := w.trial
	if w.mode != "act" {
		return w.recordError(fmt.Errorf("host: Send is only allowed in Act"))
	}
	if _, ok := t.model.Apps[name]; !ok {
		return w.recordError(Assert(false, "act", "send: no host "+name))
	}
	if len(t.commands) != 0 {
		return w.recordError(fmt.Errorf("host: send before service replies and environment changes"))
	}
	raw, err := wire.Marshal(action)
	if err != nil {
		return w.recordError(err)
	}
	t.counts[name]++
	sent := Sent{ID: fmt.Sprintf("%s#%d", name, t.counts[name]), Host: name, Step: w.Step, Action: raw}
	t.sends = append(t.sends, pendingSend{Sent: sent, index: w.index})
	return nil
}

func (w *World) command(value any) error {
	if w.mode != "act" {
		return w.recordError(fmt.Errorf("host: commands are only allowed in Act"))
	}
	raw, err := wire.Marshal(value)
	if err != nil {
		return w.recordError(err)
	}
	w.trial.commands = append(w.trial.commands, raw)
	return nil
}

// Advance asks Tear to move virtual time by a nonnegative duration after Act.
func (w *World) Advance(d time.Duration) error {
	if d < 0 {
		return w.recordError(fmt.Errorf("host: cannot advance by %s", d))
	}
	return w.command(map[string]any{"env": map[string]any{"kind": "advance", "by": map[string]string{"ns": strconv.FormatInt(int64(d), 10)}}})
}

// ReplyPart is one response fragment on Tear's local stand-in service connection.
type ReplyPart struct {
	Kind  string  `json:"kind"`
	Bytes *[]byte `json:"bytes,omitempty"`
}

// Respond writes a complete wire response and closes the connection.
func Respond(data []byte) ReplyPart { return ReplyPart{Kind: "respond", Bytes: nonNilBytes(data)} }

// Stream writes bytes without closing the connection.
func Stream(data []byte) ReplyPart { return ReplyPart{Kind: "send", Bytes: nonNilBytes(data)} }

func nonNilBytes(b []byte) *[]byte {
	if b == nil {
		b = []byte{}
	}
	return &b
}

// EndStream finishes a streamed response cleanly.
func EndStream() ReplyPart { return ReplyPart{Kind: "end"} }

// CutStream aborts the connection instead of completing the response.
func CutStream() ReplyPart { return ReplyPart{Kind: "cut"} }

// ReplyService answers an open call using the runner's local service port.
// A client should drain the response while the runner writes it, not wait
// until Settle to start reading. Apply the result to the app in Settle.
func (w *World) ReplyService(call Call, part ReplyPart) error {
	if !slices.Contains(w.trial.test.Services, call.Service) {
		return w.recordError(fmt.Errorf("host: undeclared service %q", call.Service))
	}
	return w.command(map[string]any{"serviceReply": map[string]any{"service": call.Service, "call": call.ID, "part": part}})
}
