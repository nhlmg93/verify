package schedule

import (
	"encoding/binary"
	"slices"
)

// A label address ignores task order but not duplicate names. Length prefixes
// keep arbitrary names (including embedded NULs) unambiguous.
type labelAddress struct {
	key string
	nth uint32
}

func nameSetKey(names []string) string {
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	var key []byte
	for _, name := range sorted {
		key = binary.AppendUvarint(key, uint64(len(name)))
		key = append(key, name...)
	}
	return string(key)
}

type occurrences map[string]uint32

func (seen occurrences) next(names []string) labelAddress {
	key := nameSetKey(names)
	seen[key]++
	return labelAddress{key, seen[key]}
}

// Addressed returns only deviations, counting even default picks toward Nth.
// The result can be passed to Schedule.Replay after task IDs have changed.
func (l Log) Addressed() []ReplayDecision {
	seen := make(occurrences)
	var replay []ReplayDecision
	for at, d := range l.Decisions {
		names := slices.Clone(d.Runnable)
		for i, id := range names {
			if label, ok := l.Labels[id]; ok {
				names[i] = label
			}
		}
		addr := seen.next(names)
		if d.Pick != 0 {
			replay = append(replay, ReplayDecision{At: uint32(at), Pick: uint32(d.Pick), Among: names, Nth: addr.nth})
		}
	}
	return replay
}

type replayIndex struct {
	byPoint map[uint64]uint32
	byName  map[labelAddress]int
	labeled []ReplayDecision // in input order; clear Among when matched
	seen    occurrences
}

func indexReplay(replay []ReplayDecision) *replayIndex {
	r := &replayIndex{byPoint: make(map[uint64]uint32)}
	// Each address is visited at most once. The first decision at it wins.
	for _, d := range replay {
		if d.Among == nil {
			if _, exists := r.byPoint[uint64(d.At)]; !exists {
				r.byPoint[uint64(d.At)] = d.Pick
			}
			continue
		}
		if r.byName == nil {
			r.byName = make(map[labelAddress]int)
			r.seen = make(occurrences)
		}
		addr := labelAddress{nameSetKey(d.Among), max(d.Nth, 1)}
		if _, exists := r.byName[addr]; !exists {
			r.byName[addr] = len(r.labeled)
		}
		d.Among = slices.Clone(d.Among)
		r.labeled = append(r.labeled, d)
	}
	return r
}

func (r *replayIndex) pick(point uint64, ordered []orderedTask) int {
	if r.byName != nil {
		names := make([]string, len(ordered))
		for i, task := range ordered {
			names[i] = task.name()
		}
		if i, ok := r.byName[r.seen.next(names)]; ok {
			d := r.labeled[i]
			r.labeled[i].Among = nil
			return resolveLabel(d, names)
		}
	}
	return int(min(uint64(r.byPoint[point]), uint64(len(ordered)-1)))
}

// Clamp in the recorded order first, then find the same occurrence of the
// target name in live order (e.g. the second "worker", not the first).
func resolveLabel(d ReplayDecision, names []string) int {
	pick := min(uint64(d.Pick), uint64(len(d.Among)-1))
	target := d.Among[pick]
	duplicates := 0
	for _, name := range d.Among[:pick] {
		if name == target {
			duplicates++
		}
	}
	for i, name := range names {
		if name == target {
			if duplicates == 0 {
				return i
			}
			duplicates--
		}
	}
	return 0 // unreachable for matching multisets
}

// Unmatched snapshots the label-addressed decisions not yet applied. A missing
// label never falls back to At: the matching choice may still come later.
func (s *Scheduler) Unmatched() []ReplayDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ReplayDecision
	if r := s.step.replay; r != nil {
		for _, d := range r.labeled {
			if d.Among != nil {
				d.Among = slices.Clone(d.Among)
				out = append(out, d)
			}
		}
	}
	return out
}
