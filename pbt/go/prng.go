package pbt

import "github.com/nhlmg93/verify/pbt/go/internal/core"

// prng consumes the core's prefetched SplitMix64 words, then refills from
// the state immediately after that prefix. No state is shared across trials.
type prng struct {
	words []uint64
	next  uint64
	chunk int
}

func (r *prng) word() uint64 {
	if len(r.words) == 0 {
		r.chunk = min(1024, max(64, 4*r.chunk))
		r.words, r.next = core.Fill(r.next, r.chunk)
	}
	x := r.words[0]
	r.words = r.words[1:]
	return x
}

// below samples without modulo bias. Zero denotes the full 64-bit domain;
// a singleton records an atom but consumes no entropy (§2.2).
func (r *prng) below(width uint64) uint64 {
	switch width {
	case 0:
		return r.word()
	case 1:
		return 0
	}
	threshold := -width % width
	for {
		if x := r.word(); x >= threshold {
			return x % width
		}
	}
}

func (r *prng) chance(p float64) bool {
	const scale = 1 << 53
	return p >= 1 || p > 0 && float64(r.below(scale)) < p*scale
}

func (r *prng) weightedIndex(weights []uint32, total uint64) int {
	ticket := r.below(total)
	for i, weight := range weights {
		if ticket < uint64(weight) {
			return i
		}
		ticket -= uint64(weight)
	}
	panic("pbt: inconsistent weight total")
}
