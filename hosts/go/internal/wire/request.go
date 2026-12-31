// Package wire implements tear's v4 local host protocol. The channel owns
// transport, line endings and chunk reassembly; this package handles one frame.
package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/nhlmg93/verify/hosts/go/schedule"
)

const maxID = 1<<53 - 1 // Every host, including JavaScript, must read the same ID.

// Request holds the fields of one operation. A turn with nil Deliver runs timers.
type Request struct {
	ID                                       uint64
	Op                                       string
	Seed, NowNS                              uint64
	Node                                     string
	Nodes                                    []string
	URLs                                     map[string]string
	DataDir, SharedDir, RecordDir, Test, Bug string
	Restart                                  bool
	Calls                                    []Call
	Action, Deliver                          json.RawMessage
	Runtime                                  *schedule.Schedule
}

// Call is an open service call. Each header retains its values in arrival order.
type Call struct {
	ID, Service, Method, Path string
	Headers                   map[string][]string
	Body                      json.RawMessage
	Started                   bool
}

// Decode reads one reassembled request. On error, only a usable ID is returned
// so the host can address a protocol error to the request that caused it.
func Decode(frame []byte) (Request, error) {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(frame, &values); err != nil || values == nil {
		return Request{ID: partialID(frame)}, fmt.Errorf("host request: expected one JSON object")
	}
	id, err := strconv.ParseUint(string(values["id"]), 10, 53)
	if err != nil {
		return Request{}, fmt.Errorf("host request: missing or invalid id (expected 0..%d)", maxID)
	}
	if _, err := checkJSON(frame, false); err != nil {
		return Request{ID: id}, fmt.Errorf("host request: %w", err)
	}
	if string(values["v"]) != "4" {
		return Request{ID: id}, fmt.Errorf("host request: unsupported protocol version (expected 4)")
	}
	delete(values, "v")
	delete(values, "id")
	f := fields{values: values}
	r := Request{ID: id, Op: f.name("op")}
	switch r.Op {
	case "describe", "close":
	case "open":
		r.decodeOpen(&f)
	case "choices", "check", "reply":
		if r.Op == "reply" {
			r.Node = f.name("node")
		}
		r.NowNS = f.decimal("nowNs")
		r.decodeCalls(&f)
	case "settle", "evict":
		r.Node = f.name("node")
		r.NowNS = f.decimal("nowNs")
	case "act", "turn":
		r.Node = f.name("node")
		r.NowNS = f.decimal("nowNs")
		r.decodeSchedules(&f)
		switch {
		case r.Op == "act":
			r.Action = f.take("action")
		case f.values["deliver"] != nil:
			r.Deliver = f.take("deliver")
		case string(f.take("timers")) != "true":
			f.fail("a turn needs either deliver or timers: true")
		}
	default:
		f.fail("unknown op %q", r.Op)
	}
	if err := f.finish(); err != nil {
		return Request{ID: id}, fmt.Errorf("%s request: %w", r.Op, err)
	}
	return r, nil
}

// A truncated frame can still have a complete top-level id. Never use a nested
// id (for example the id of a service call) or guess one from text in a string.
func partialID(frame []byte) uint64 {
	dec := json.NewDecoder(bytes.NewReader(frame))
	if tok, _ := dec.Token(); tok != json.Delim('{') {
		return 0
	}
	for dec.More() {
		key, err := dec.Token()
		var raw json.RawMessage
		if err != nil || dec.Decode(&raw) != nil {
			break
		}
		if key == "id" {
			if id, err := strconv.ParseUint(string(raw), 10, 53); err == nil {
				return id
			}
			break
		}
	}
	return 0
}

func (r *Request) decodeOpen(f *fields) {
	r.Seed = f.decimal("seed")
	r.NowNS = f.decimal("nowNs")
	var nodes []*string // Unmarshalling null into a string silently gives "".
	f.read("nodes", &nodes)
	r.Nodes = make([]string, len(nodes))
	seen := make(map[string]bool, len(nodes))
	for i, node := range nodes {
		if node == nil || seen[*node] {
			f.fail("nodes must be unique strings")
			return
		}
		r.Nodes[i] = *node
		seen[*node] = true
	}
	var urls map[string]*string
	f.read("urls", &urls)
	r.URLs = make(map[string]string, len(urls))
	for name, url := range urls {
		if url == nil {
			f.fail("urls must be an object of strings")
			return
		}
		r.URLs[name] = *url
	}
	f.read("dataDir", &r.DataDir)
	if f.values["sharedDir"] != nil {
		f.read("sharedDir", &r.SharedDir)
	}
	if f.values["recordDir"] != nil {
		f.read("recordDir", &r.RecordDir)
	}
	if f.values["test"] != nil {
		r.Test = f.name("test")
	}
	if string(f.values["bug"]) == "null" {
		f.take("bug")
	} else {
		f.read("bug", &r.Bug)
	}
	f.read("restart", &r.Restart)
}

func (r *Request) decodeSchedules(f *fields) {
	var streams fields
	f.read("schedules", &streams.values)
	// Local hosts use only runtime, but must reject malformed schedules even
	// for streams they don't run. Schedule.UnmarshalJSON checks each stream.
	for _, key := range []string{"platform", "runtime", "db"} {
		if streams.values[key] != nil {
			var s schedule.Schedule
			streams.read(key, &s)
			if key == "runtime" {
				r.Runtime = &s
			}
		}
	}
	if err := streams.finish(); err != nil {
		f.fail("schedules: %w", err)
	}
}

func (r *Request) decodeCalls(f *fields) {
	var calls []map[string]json.RawMessage
	f.read("calls", &calls)
	if f.err != nil {
		return
	}
	r.Calls = make([]Call, len(calls))
	seen := make(map[string]bool, len(calls))
	for i, values := range calls {
		c := &r.Calls[i]
		item := fields{values: values}
		c.ID = item.name("id")
		c.Service = item.name("service")
		c.Method = item.name("method")
		c.Path = item.name("path")
		c.Body = item.take("body")
		item.read("started", &c.Started)
		c.Headers = item.headers()
		if err := item.finish(); err != nil {
			f.fail("calls[%d]: %w", i, err)
			return
		}
		if seen[c.ID] {
			f.fail("duplicate open call id %q", c.ID)
			return
		}
		seen[c.ID] = true
	}
}

func (f *fields) headers() map[string][]string {
	var raw map[string]json.RawMessage
	f.read("headers", &raw)
	headers := make(map[string][]string, len(raw))
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		value := raw[key]
		if key == "" {
			f.fail("empty header name")
			return nil
		}
		if value[0] == '"' {
			var s string
			if err := json.Unmarshal(value, &s); err != nil {
				f.fail("header %q: %w", key, err)
				return nil
			}
			headers[key] = []string{s}
			continue
		}
		var list []*string
		if err := json.Unmarshal(value, &list); err != nil || len(list) < 2 {
			f.fail("header %q must be a string or at least two strings", key)
			return nil
		}
		for _, s := range list {
			if s == nil {
				f.fail("header %q contains null", key)
				return nil
			}
			headers[key] = append(headers[key], *s)
		}
	}
	return headers
}

// Consume exact, case-sensitive fields and retain the first decoding error.
// finish rejects anything the selected operation didn't consume, even null.
type fields struct {
	values map[string]json.RawMessage
	err    error
}

func (f *fields) fail(format string, args ...any) {
	if f.err == nil {
		f.err = fmt.Errorf(format, args...)
	}
}

func (f *fields) take(key string) json.RawMessage {
	raw := f.values[key]
	if raw == nil {
		f.fail("missing field %q", key)
	}
	delete(f.values, key)
	return raw
}

func (f *fields) read(key string, dst any) {
	if f.err != nil {
		return
	}
	raw := f.take(key)
	if raw == nil {
		return
	}
	if string(raw) == "null" {
		f.fail("%s must not be null", key)
	} else if err := json.Unmarshal(raw, dst); err != nil {
		f.fail("%s: %w", key, err)
	}
}

func (f *fields) name(key string) string {
	var s string
	f.read(key, &s)
	if s == "" {
		f.fail("%s must not be empty", key)
	}
	return s
}

func (f *fields) decimal(key string) uint64 {
	var s string
	f.read(key, &s)
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || strconv.FormatUint(n, 10) != s {
		f.fail("%s must be a decimal uint64 string without leading zeros", key)
	}
	return n
}

func (f *fields) finish() error {
	if f.err == nil && len(f.values) != 0 {
		f.fail("unknown field %q", slices.Sorted(maps.Keys(f.values))[0])
	}
	return f.err
}
