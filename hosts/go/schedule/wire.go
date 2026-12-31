package schedule

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf8"
)

// UnmarshalJSON accepts exactly one v4 strategy or replay object. In particular,
// a seed is a canonical decimal string, never a JSON number or a float64.
func (s *Schedule) UnmarshalJSON(data []byte) error {
	var next Schedule
	var seed string
	var calls uint32
	seen, err := decodeFields(data, map[string]any{
		"strategy": &next.Strategy, "seed": &seed, "depth": &next.Depth,
		"points": &next.Points, "replay": &next.Replay, "calls": &calls,
	})
	if err != nil {
		return fmt.Errorf("schedule: %w", err)
	}
	if seen["calls"] && int(calls) < 1 {
		return fmt.Errorf("schedule: calls must be a positive int")
	}
	next.Calls = int(calls)
	if seen["replay"] {
		if seen["strategy"] || seen["seed"] || seen["depth"] || seen["points"] {
			return fmt.Errorf("schedule: replay only accepts replay and calls")
		}
	} else {
		if next.Strategy != Random && next.Strategy != PCT {
			return fmt.Errorf("schedule: expected strategy random or pct, or replay")
		}
		next.Seed, err = strconv.ParseUint(seed, 10, 64)
		if err != nil || strconv.FormatUint(next.Seed, 10) != seed {
			return fmt.Errorf("schedule: seed must be a canonical decimal uint64 string")
		}
		if seen["depth"] && (next.Depth == 0 || next.Depth > MaxPCTDepth) {
			return fmt.Errorf("schedule: depth must be between 1 and %d", MaxPCTDepth)
		}
		if seen["points"] && next.Points == 0 {
			return fmt.Errorf("schedule: points must be at least 1")
		}
	}
	*s = next
	return nil
}

// UnmarshalJSON checks a replay entry, including the required at and pick even
// for a decision addressed by label.
func (d *ReplayDecision) UnmarshalJSON(data []byte) error {
	var next ReplayDecision
	var among []*string // encoding/json otherwise accepts null as an empty string.
	seen, err := decodeFields(data, map[string]any{
		"at": &next.At, "pick": &next.Pick, "among": &among, "nth": &next.Nth,
	})
	if err != nil {
		return err
	}
	if !seen["at"] || !seen["pick"] {
		return fmt.Errorf("replay decision requires at and pick")
	}
	if seen["nth"] && next.Nth == 0 {
		return fmt.Errorf("replay decision nth must be at least 1")
	}
	if seen["among"] {
		next.Among = make([]string, len(among))
		for i, name := range among {
			if name == nil {
				return fmt.Errorf("replay decision among[%d] must be a string", i)
			}
			next.Among[i] = *name
		}
	}
	*d = next
	return nil
}

// Unlike decoding directly into a struct, this rejects duplicate, case-folded
// and null fields. Use typed destinations to enforce the integer wire widths.
func decodeFields(data []byte, fields map[string]any) (map[string]bool, error) {
	if !utf8.Valid(data) || !validSurrogates(data) {
		return nil, fmt.Errorf("invalid Unicode in schedule object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("expected a JSON object")
	}
	seen := make(map[string]bool, len(fields))
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok || fields[key] == nil {
			return nil, fmt.Errorf("unknown field %q", key)
		}
		if seen[key] {
			return nil, fmt.Errorf("duplicate field %q", key)
		}
		seen[key] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		if raw[0] == 'n' {
			return nil, fmt.Errorf("%s must not be null", key)
		}
		if err := json.Unmarshal(raw, fields[key]); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
	}
	_, err := dec.Token()
	return seen, err
}

// encoding/json silently replaces unpaired UTF-16 escapes with U+FFFD, which
// would make distinct task identities match. JSON syntax is checked by Unmarshal.
func validSurrogates(data []byte) bool {
	for i := 0; i+5 < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if data[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		i += 4
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code > 0xdbff || i+6 >= len(data) || string(data[i+1:i+3]) != `\u` {
			return false
		}
		low, _ := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

// MarshalJSON preserves the v4 strategy/replay distinction and quotes every seed.
func (s Schedule) MarshalJSON() ([]byte, error) {
	if s.Strategy != "" {
		return json.Marshal(struct {
			Strategy Kind   `json:"strategy"`
			Seed     uint64 `json:"seed,string"`
			Depth    uint32 `json:"depth,omitempty"`
			Points   uint32 `json:"points,omitempty"`
			Calls    int    `json:"calls,omitempty"`
		}{s.Strategy, s.Seed, s.Depth, s.Points, s.Calls})
	}
	if s.Replay == nil {
		s.Replay = []ReplayDecision{}
	}
	return json.Marshal(struct {
		Replay []ReplayDecision `json:"replay"`
		Calls  int              `json:"calls,omitempty"`
	}{s.Replay, s.Calls})
}

// MarshalJSON keeps an empty among distinct from an absent one (index replay).
func (d ReplayDecision) MarshalJSON() ([]byte, error) {
	var among *[]string
	if d.Among != nil {
		among = &d.Among
	}
	return json.Marshal(struct {
		At    uint32    `json:"at"`
		Pick  uint32    `json:"pick"`
		Among *[]string `json:"among,omitempty"`
		Nth   uint32    `json:"nth,omitempty"`
	}{d.At, d.Pick, among, d.Nth})
}

// MarshalJSON always emits decisions as an array, including for the zero log.
func (l Log) MarshalJSON() ([]byte, error) {
	type wireLog Log
	if l.Decisions == nil {
		l.Decisions = []Decision{}
	}
	return json.Marshal(wireLog(l))
}
