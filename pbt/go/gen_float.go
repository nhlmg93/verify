package pbt

import (
	"math"
	"slices"
)

// FloatOptions controls special IEEE-754 values. By default only finite values
// are drawn, including negative zero when the interval contains zero.
type FloatOptions struct {
	AllowNaN       bool
	AllowInfinity  bool
	NoNegativeZero bool
}

// Float64 draws across the full binary64 range.
func Float64(options ...FloatOptions) Gen[float64] {
	return Float64Range(-math.MaxFloat64, math.MaxFloat64, options...)
}

// Float64Range draws binary64 values with finite bounds [lo, hi]. Enabled
// infinities and NaN are extra possibilities independent of the bounds.
func Float64Range(lo, hi float64, options ...FloatOptions) Gen[float64] {
	f := floatFormat{52, 1023, 1 << 63}
	return Map(f.generate(lo, hi, optionalArg(options, FloatOptions{})), math.Float64frombits)
}

// Float32 draws across the full binary32 range.
func Float32(options ...FloatOptions) Gen[float32] {
	return Float32Range(-math.MaxFloat32, math.MaxFloat32, options...)
}

// Float32Range draws directly from binary32 buckets, never by rounding a
// binary64 draw. Enabled infinities and NaN are additional to [lo, hi].
func Float32Range(lo, hi float32, options ...FloatOptions) Gen[float32] {
	f := floatFormat{23, 127, 1 << 31}
	bits := f.generate(float64(lo), float64(hi), optionalArg(options, FloatOptions{}))
	return Map(bits, func(x uint64) float32 { return math.Float32frombits(uint32(x)) })
}

type floatFormat struct {
	mantissaBits uint
	bias         int
	signBit      uint64
}

func (f floatFormat) bits(x float64) uint64 {
	if x == 0 {
		return 0
	} // negative zero is never a finite-class edge
	if f.mantissaBits == 23 {
		return uint64(math.Float32bits(float32(x)))
	}
	return math.Float64bits(x)
}

func (f floatFormat) generate(lo, hi float64, opt FloatOptions) Gen[uint64] {
	if !(lo <= hi) || math.IsInf(lo, 0) || math.IsInf(hi, 0) {
		panic("pbt: float bounds must be finite and ordered")
	}
	inf := uint64(2*f.bias+1) << f.mantissaBits
	classes := []uint64{0} // class 0 is finite; all others hold their exact bits
	if !opt.NoNegativeZero && lo <= 0 && hi >= 0 {
		classes = append(classes, f.signBit)
	}
	if opt.AllowInfinity {
		classes = append(classes, inf, f.signBit|inf)
	}
	if opt.AllowNaN {
		classes = append(classes, inf|1<<(f.mantissaBits-1))
	}

	// Positive magnitudes include zero. Negative magnitudes start at the
	// least subnormal: -0 can only come from its own class.
	var ranges []floatBuckets
	if hi >= 0 {
		ranges = append(ranges, f.buckets(0, f.bits(max(0, lo)), f.bits(hi)))
	}
	if lo < 0 {
		ranges = append(ranges, f.buckets(f.signBit, max(1, f.bits(max(0, -hi))), f.bits(-lo)))
	}
	edges := f.finiteEdges(lo, hi, inf-1)
	return Record(func(s *Source) uint64 {
		width := uint64(len(classes))
		var class, bits uint64
		edge := s.edge()
		switch {
		case edge:
			index := s.rng.below(uint64(len(edges) + len(classes) - 1))
			if index < uint64(len(edges)) {
				bits = edges[index]
			} else {
				class = index - uint64(len(edges)) + 1
			}
			s.record(class, width, 0)
		case s.mode == exploreMode:
			if width > 1 && s.rng.below(16) == 0 {
				class = 1 + s.rng.below(width-1)
			}
			s.record(class, width, 0)
		default:
			class = s.atom(width, 0)
		}
		if class != 0 {
			return classes[class]
		}
		if edge {
			var index uint64
			if len(ranges) == 2 && bits&f.signBit != 0 {
				index = 1
			}
			s.record(index, uint64(len(ranges)), 0)
			ranges[index].recordEdge(s, bits&^f.signBit)
			return bits
		}
		b := ranges[s.atom(uint64(len(ranges)), 0)]
		start, end := b.interval(int(s.atom(uint64(b.count), 0)))
		return b.sign | (start + s.atom(end-start+1, 0))
	})
}

func (f floatFormat) finiteEdges(lo, hi float64, maxBits uint64) []uint64 {
	fromBits := func(bits uint64) float64 {
		if f.mantissaBits == 23 {
			return float64(math.Float32frombits(uint32(bits)))
		}
		return math.Float64frombits(bits)
	}
	subnormal, normal, largest := fromBits(1), fromBits(1<<f.mantissaBits), fromBits(maxBits)
	var edges []uint64
	for _, x := range [...]float64{0, 1, -1, 0.5, -0.5, lo, hi, subnormal, -subnormal, normal, -normal, largest, -largest} {
		if lo <= x && x <= hi {
			bits := f.bits(x)
			if !slices.Contains(edges, bits) {
				edges = append(edges, bits)
			}
		}
	}
	return edges
}

// floatBuckets describes one sign's magnitude interval in bit order. Buckets
// are +0 (if present), normal exponents alternating around the bias, then
// subnormals. Compute both directions without materializing ~2048 entries.
type floatBuckets struct {
	floatFormat
	sign, lo, hi                    uint64
	firstNormal, lastNormal, center int
	zero, count                     int
}

func (f floatFormat) buckets(sign, lo, hi uint64) floatBuckets {
	b := floatBuckets{floatFormat: f, sign: sign, lo: lo, hi: hi}
	if lo == 0 {
		b.zero = 1
	}
	b.firstNormal = max(1, int(lo>>f.mantissaBits))
	b.lastNormal = int(hi >> f.mantissaBits)
	b.center = min(b.lastNormal, max(b.firstNormal, f.bias))
	b.count = b.zero + b.lastNormal - b.firstNormal + 1
	if hi > 0 && lo < 1<<f.mantissaBits {
		b.count++
	}
	return b
}

// interval returns the inclusive bit bounds of a bucket. Differences within
// one bucket are exactly mantissa offsets, even for clipped endpoints.
func (b floatBuckets) interval(index int) (uint64, uint64) {
	if index < b.zero {
		return 0, 0
	}
	i := index - b.zero
	var exponent int
	if i <= b.lastNormal-b.firstNormal {
		lower, upper := b.center-b.firstNormal, b.lastNormal-b.center
		switch {
		case i > 2*lower:
			exponent = b.firstNormal + i
		case i > 2*upper:
			exponent = b.lastNormal - i
		case i%2 == 1:
			exponent = b.center + (i+1)/2
		default:
			exponent = b.center - i/2
		}
	}
	start := uint64(exponent) << b.mantissaBits
	end := (uint64(exponent+1) << b.mantissaBits) - 1
	return max(1, b.lo, start), min(b.hi, end)
}

func (b floatBuckets) recordEdge(s *Source, magnitude uint64) {
	e := int(magnitude >> b.mantissaBits)
	var index int
	switch {
	case magnitude == 0:
		index = 0
	case e == 0:
		index = b.count - 1
	case e > b.center:
		d := e - b.center
		index = b.zero + d + min(d-1, b.center-b.firstNormal)
	default:
		d := b.center - e
		index = b.zero + d + min(d, b.lastNormal-b.center)
	}
	start, end := b.interval(index)
	s.record(uint64(index), uint64(b.count), 0)
	s.record(magnitude-start, end-start+1, 0)
}
