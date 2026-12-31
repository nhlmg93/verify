package pbt

import (
	"math"
	"math/big"
	"slices"
)

// Int128Range draws a fresh signed 128-bit integer in [lo, hi]. It copies
// the bounds and optional shrink origin; the default origin is zero clamped
// to the range.
func Int128Range(lo, hi *big.Int, origin ...*big.Int) Gen[*big.Int] {
	return integer128Range(lo, hi, true, origin)
}

// Uint128Range is Int128Range for the unsigned 128-bit domain.
func Uint128Range(lo, hi *big.Int, origin ...*big.Int) Gen[*big.Int] {
	return integer128Range(lo, hi, false, origin)
}

func integer128Range(lo, hi *big.Int, signed bool, origin []*big.Int) Gen[*big.Int] {
	one := big.NewInt(1)
	limit := new(big.Int).Lsh(one, 127)
	minValue := new(big.Int)
	if signed {
		minValue.Neg(limit)
	} else {
		limit.Lsh(limit, 1)
	}
	if lo == nil || hi == nil || lo.Cmp(hi) > 0 || lo.Cmp(minValue) < 0 || hi.Cmp(limit) >= 0 {
		panic("pbt: invalid 128-bit integer bounds")
	}
	lo = new(big.Int).Set(lo)
	anchor := new(big.Int)
	if lo.Sign() > 0 {
		anchor = lo
	} else if hi.Sign() < 0 {
		anchor = hi
	}
	anchor = optionalArg(origin, anchor)
	if anchor == nil || anchor.Cmp(lo) < 0 || anchor.Cmp(hi) > 0 {
		panic("pbt: 128-bit integer origin outside bounds")
	}
	span := splitOffset(hi, lo)
	target := splitOffset(anchor, lo)
	edges := integer128Edges(lo, hi, anchor, signed, span.high != 0)
	if span.high == 0 {
		var offsets []uint64
		if span.low != 0 {
			for _, edge := range edges {
				offsets = append(offsets, edge.low)
			}
		}
		return NewGen(func(s *Source) *big.Int {
			v := s.biasedAtom(span.low+1, target.low, offsets)
			return new(big.Int).Add(lo, new(big.Int).SetUint64(v))
		})
	}
	return Record(func(s *Source) *big.Int {
		var offset offset128
		if s.mode == exploreMode {
			if s.edge() {
				offset = edges[s.rng.below(uint64(len(edges)))]
			} else {
				// A partial top bucket must not have the probability of a full one.
				for {
					offset = offset128{s.rng.below(span.high + 1), s.rng.word()}
					if offset.high < span.high || offset.low <= span.low {
						break
					}
				}
			}
			s.record(offset.high, span.high+1, target.high)
		} else {
			offset.high = s.atom(span.high+1, target.high)
		}
		var width, toward uint64
		if offset.high == span.high {
			width = span.low + 1
		}
		switch {
		case offset.high < target.high:
			toward = math.MaxUint64
		case offset.high == target.high:
			toward = target.low
		}
		if s.mode == exploreMode {
			s.record(offset.low, width, toward)
		} else {
			offset.low = s.atom(width, toward)
		}
		v := new(big.Int).SetUint64(offset.high)
		v.Lsh(v, 64).Add(v, new(big.Int).SetUint64(offset.low))
		return v.Add(v, lo)
	})
}

type offset128 struct{ high, low uint64 }

func splitOffset(value, lo *big.Int) offset128 {
	v := new(big.Int).Sub(value, lo)
	low := v.Uint64()
	return offset128{v.Rsh(v, 64).Uint64(), low}
}

func integer128Edges(lo, hi, anchor *big.Int, signed, wide bool) []offset128 {
	var edges []offset128
	add := func(v *big.Int) {
		if v.Cmp(lo) < 0 || v.Cmp(hi) > 0 {
			return
		}
		offset := splitOffset(v, lo)
		if !slices.Contains(edges, offset) {
			edges = append(edges, offset)
		}
	}
	one := big.NewInt(1)
	power := func(n uint) *big.Int { return new(big.Int).Lsh(one, n) }
	add(anchor)
	add(lo)
	add(hi)
	add(new(big.Int).Add(anchor, one))
	add(new(big.Int).Sub(anchor, one))
	switch {
	case !signed:
		for _, c := range [...]uint64{1, 127, 255, 32767, 65535, math.MaxUint64} {
			add(new(big.Int).SetUint64(c))
		}
		add(power(127))
		add(new(big.Int).Sub(power(128), one))
	case wide:
		add(big.NewInt(math.MaxInt64))
		add(big.NewInt(math.MinInt64))
		add(new(big.Int).SetUint64(math.MaxUint64))
		add(power(96))
		add(new(big.Int).Neg(power(96)))
		add(new(big.Int).Sub(power(127), one))
		add(new(big.Int).Neg(power(127)))
	default:
		for _, c := range integerEdgeConstants() {
			add(big.NewInt(c))
		}
	}
	return edges
}
