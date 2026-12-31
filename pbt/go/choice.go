package pbt

import "github.com/nhlmg93/verify/pbt/go/internal/core"

type generatorAbort string

func (e generatorAbort) Error() string { return string(e) }

const (
	errFiltered generatorAbort = "pbt: generator rejected all attempts"
	errTooLarge generatorAbort = "pbt: choice tape exceeds 65536 atoms or spans"
)

type sourceMode uint8

const (
	replayMode sourceMode = iota
	exploreMode
	fallbackMode
)

const (
	spanArg uint8 = iota
	spanCollection
	spanElem
	spanAlt
	spanCustom
)

const maxTapeAtoms = 65536
const maxTapeSpans = 65536

// Source is the runner's choice stream for one trial. Draw subgenerators
// sequentially on the supplied source; do not retain it or share it across goroutines.
type Source struct {
	rng    prng
	mode   sourceMode
	bias   bool
	replay []uint64

	atoms  []uint64 // value, width, shrink target triples
	spans  []core.Span
	inArg  bool
	labels []string
}

func exploreSource(words []uint64, next uint64) *Source {
	return &Source{rng: prng{words: words, next: next}, mode: exploreMode, bias: true}
}

func replaySource(words []uint64, fallback *uint64) *Source {
	if len(words)%3 != 0 {
		panic("pbt: incomplete replay atom")
	}
	s := &Source{replay: words}
	if fallback != nil {
		s.mode = fallbackMode
		s.rng.next = *fallback
	}
	return s
}

// tape returns only choices actually consumed, in the domains used by this draw.
func (s *Source) tape() ([]uint64, []core.Span) {
	return s.atoms, s.spans
}

func (s *Source) position() uint32 {
	return uint32(len(s.atoms) / 3)
}

func (s *Source) begin(kind uint8, start uint32) int {
	if len(s.spans) >= maxTapeSpans {
		panic(errTooLarge)
	}
	s.spans = append(s.spans, core.Span{Kind: kind, Start: start})
	return len(s.spans) - 1
}

func (s *Source) end(index int) {
	s.spans[index].End = s.position()
}

func (s *Source) record(value, width, toward uint64) uint64 {
	if len(s.atoms) >= 3*maxTapeAtoms {
		panic(errTooLarge)
	}
	s.atoms = append(s.atoms, value, width, toward)
	return value
}

func (s *Source) atom(width, toward uint64) uint64 {
	value := toward // exhausted shrink/replay tape: choose rank zero
	if len(s.replay) != 0 {
		old := s.replay[:3]
		s.replay = s.replay[3:]
		value = old[0]
		if old[1] != 0 && (value >= old[1] || old[2] >= old[1]) {
			panic("pbt: invalid replay atom")
		}
		if old[1] != width || old[2] != toward {
			value = core.Clamp(value, old[1], old[2], width, toward)
		}
	} else if s.mode != replayMode {
		value = s.rng.below(width)
	}
	return s.record(value, width, toward)
}

// An edge coin is never itself recorded. Replay sees just an ordinary atom.
func (s *Source) edge() bool {
	return s.bias && s.rng.below(8) == 0
}

func (s *Source) biasedAtom(width, toward uint64, edges []uint64) uint64 {
	if len(edges) > 0 && s.edge() {
		return s.record(edges[s.rng.below(uint64(len(edges)))], width, toward)
	}
	return s.atom(width, toward)
}
