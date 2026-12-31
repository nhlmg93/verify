package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/nhlmg93/verify/hosts/go/schedule"
)

// Reply is a quiet local host reply. Nil Result and State are absent, distinct
// from JSON null. An empty Node leaves the timers object empty.
type Reply struct {
	ID          uint64
	Node        string
	NextTimerNS *uint64
	Result      json.RawMessage
	State       json.RawMessage
	Runtime     schedule.Log
	Events      []Event
	Commands    []json.RawMessage
	Labels      []Label
	Error       *HostError
}

// Event is stamped with tear's virtual clock, in Unix-epoch nanoseconds.
type Event struct {
	Node, Name string
	TimeNS     uint64
	Data       json.RawMessage
}

// Label is a coverage tag. An empty Category means the default, events.
type Label struct {
	Category, Tag string
}

// HostError carries a Failure exactly when Kind is "assert".
type HostError struct {
	Kind, Message, Stack string
	Failure              *Failure
}

// Failure identifies a test assertion or known bug and its optional evidence.
type Failure struct {
	Name, Message, Issue        string
	KnownBug                    bool
	Expected, Observed, Pattern json.RawMessage
}

// Encode returns a v4 reply without a line ending. Follow Rust's ReplyWireRef
// field order and insert raw app values without reformatting or HTML escaping.
func Encode(r Reply) ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	var w replyWriter
	w.WriteString(`{"v":4,"id":`)
	w.WriteString(strconv.FormatUint(r.ID, 10))
	if r.Error != nil {
		w.WriteString(`,"ok":false,"error":`)
		w.hostError(r.Error)
	} else {
		w.WriteString(`,"ok":true`)
		w.optionalRaw(`,"result":`, r.Result)
	}
	w.WriteString(`,"idle":true,"out":[],"nextTimerNs":`)
	timer := "null"
	if r.NextTimerNS != nil {
		timer = `"` + strconv.FormatUint(*r.NextTimerNS, 10) + `"`
	}
	w.WriteString(timer)
	w.WriteString(`,"timers":{`)
	if r.Node != "" {
		w.value(r.Node)
		w.WriteByte(':')
		w.WriteString(timer)
	}
	w.WriteString(`},"events":[`)
	for i, e := range r.Events {
		if i > 0 {
			w.WriteByte(',')
		}
		w.WriteString(`{"node":`)
		w.value(e.Node)
		w.WriteString(`,"name":`)
		w.value(e.Name)
		w.WriteString(`,"tNs":"`)
		w.WriteString(strconv.FormatUint(e.TimeNS, 10))
		w.WriteByte('"')
		w.optionalRaw(`,"data":`, e.Data)
		w.WriteByte('}')
	}
	w.WriteString(`],"done":[],"decisions":{"platform":{"decisions":[],"forced":0},"runtime":`)
	w.value(r.Runtime)
	w.WriteString(`},"nodes":[]`)
	if len(r.Commands) != 0 {
		w.WriteString(`,"commands":[`)
		for i, command := range r.Commands {
			if i > 0 {
				w.WriteByte(',')
			}
			w.raw(command)
		}
		w.WriteByte(']')
	}
	w.optionalRaw(`,"state":`, r.State)
	if len(r.Labels) != 0 {
		w.WriteString(`,"labels":[`)
		for i, label := range r.Labels {
			if i > 0 {
				w.WriteByte(',')
			}
			w.WriteString(`{"tag":`)
			w.value(label.Tag)
			if label.Category != "events" {
				w.optionalString(`,"category":`, label.Category)
			}
			w.WriteByte('}')
		}
		w.WriteByte(']')
	}
	w.WriteByte('}')
	if w.err != nil {
		return nil, w.err
	}
	// Depth is a limit on the complete frame, not each app value separately.
	return checkJSON(w.Bytes(), false)
}

type replyWriter struct {
	bytes.Buffer
	err error
}

func (w *replyWriter) hostError(e *HostError) {
	w.WriteString(`{"kind":`)
	w.value(e.Kind)
	w.WriteString(`,"message":`)
	w.value(e.Message)
	w.optionalString(`,"stack":`, e.Stack)
	if f := e.Failure; f != nil {
		w.WriteString(`,"failure":{`)
		if f.Name != "" {
			w.WriteString(`"name":`)
			w.value(f.Name)
			w.WriteByte(',')
		}
		w.WriteString(`"message":`)
		w.value(f.Message)
		w.optionalRaw(`,"expected":`, f.Expected)
		w.optionalRaw(`,"observed":`, f.Observed)
		w.optionalRaw(`,"pattern":`, f.Pattern)
		if f.KnownBug {
			w.WriteString(`,"knownBug":true`)
		}
		w.optionalString(`,"issue":`, f.Issue)
		w.WriteByte('}')
	}
	w.WriteByte('}')
}

func (w *replyWriter) optionalString(key, value string) {
	if value != "" {
		w.WriteString(key)
		w.value(value)
	}
}

func (w *replyWriter) value(v any) {
	if w.err == nil {
		w.err = appendJSON(&w.Buffer, v)
	}
}

func (w *replyWriter) optionalRaw(key string, raw json.RawMessage) {
	if raw != nil {
		w.WriteString(key)
		w.raw(raw)
	}
}

func (w *replyWriter) raw(raw json.RawMessage) {
	if w.err != nil {
		return
	}
	// Check each fragment before insertion: two object fields are not a value,
	// even if they would produce valid JSON in the assembled frame.
	if !json.Valid(raw) {
		w.err = fmt.Errorf("host reply: expected one raw JSON value")
	} else if bytes.ContainsAny(raw, "\r\n") {
		w.err = json.Compact(&w.Buffer, raw)
	} else {
		w.Write(raw)
	}
}

func (r Reply) validate() error {
	if r.ID > maxID {
		return fmt.Errorf("host reply: id exceeds %d", maxID)
	}
	if e := r.Error; e != nil {
		if r.Result != nil || len(r.Labels) != 0 {
			return fmt.Errorf("host reply: failed reply cannot have result or labels")
		}
		switch e.Kind {
		case "assert", "defect", "settle-did-work", "no-quiet", "unknown-node", "not-open",
			"unhooked-traffic", "unhooked-time", "webgpu-refused", "protocol":
		default:
			return fmt.Errorf("host reply: unknown error kind %q", e.Kind)
		}
		if (e.Kind == "assert") != (e.Failure != nil) {
			return fmt.Errorf("host reply: failure required exactly for assert errors")
		}
	}
	if len(r.Labels) > 64 {
		return fmt.Errorf("host reply: more than 64 labels")
	}
	seen := make(map[Label]bool, len(r.Labels))
	for _, label := range r.Labels {
		if label.Tag == "" || len(label.Tag) > 1024 || len(label.Category) > 256 {
			return fmt.Errorf("host reply: label needs a 1..1024 byte tag and at most a 256 byte category")
		}
		if label.Category == "events" {
			label.Category = ""
		}
		if seen[label] {
			return fmt.Errorf("host reply: duplicate label %q", label.Tag)
		}
		seen[label] = true
	}
	for _, decision := range r.Runtime.Decisions {
		if decision.Pick < 0 || decision.Pick >= len(decision.Runnable) {
			return fmt.Errorf("host reply: runtime decision pick %d outside runnable tasks", decision.Pick)
		}
	}
	sends := make(map[string]bool)
	for i, raw := range r.Commands {
		if err := checkCommand(raw, sends); err != nil {
			return fmt.Errorf("host reply: commands[%d]: %w", i, err)
		}
	}
	return nil
}

func checkCommand(raw json.RawMessage, sends map[string]bool) error {
	var command, body fields
	if err := json.Unmarshal(raw, &command.values); err != nil || len(command.values) != 1 {
		return fmt.Errorf("expected exactly one command")
	}
	for kind := range command.values { // Exactly one key.
		command.read(kind, &body.values)
		if err := command.finish(); err != nil {
			return err
		}
		switch kind {
		case "serviceReply":
			body.name("service")
			body.name("call")
			body.take("part")
		case "send":
			body.name("host")
			body.take("action")
			id := body.name("id")
			if sends[id] {
				return fmt.Errorf("duplicate send id %q", id)
			}
			sends[id] = true
		case "env":
			body.name("kind") // The remaining fields depend on the environment action.
			return body.err
		default:
			return fmt.Errorf("expected send, serviceReply or env")
		}
	}
	return body.finish()
}
