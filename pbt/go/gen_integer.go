package pbt

import (
	"math"
	"reflect"
	"slices"
)

// Bool draws a boolean with the given true probability (default 0.5).
func Bool(probability ...float64) Gen[bool] {
	p := optionalArg(probability, 0.5)
	if !(0 <= p && p <= 1) {
		panic("pbt: Bool probability must be in [0,1]")
	}
	return NewGen(func(s *Source) bool {
		if p == 0 || p == 1 {
			s.atom(1, 0)
			return p == 1
		}
		if p == 0.5 || s.mode != exploreMode {
			return s.atom(2, 0) == 1
		}
		if s.rng.chance(p) {
			s.record(1, 2, 0)
			return true
		}
		s.record(0, 2, 0)
		return false
	})
}

type integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr
}

// IntegerRange draws any Go integer type in [lo, hi], shrinking toward origin
// (default zero, clamped to the range). Bounds and origin have the same type.
func IntegerRange[T integer](lo, hi T, origin ...T) Gen[T] {
	if lo > hi {
		panic("pbt: IntegerRange lower bound exceeds upper bound")
	}
	anchor := optionalArg(origin, min(hi, max(lo, 0)))
	if anchor < lo || anchor > hi {
		panic("pbt: IntegerRange origin outside bounds")
	}
	// Unsigned arithmetic handles crossing zero and width 2^64 (encoded as 0).
	width := uint64(hi) - uint64(lo) + 1
	toward := uint64(anchor) - uint64(lo)
	var edges []uint64
	if width != 1 {
		add := func(x T) {
			offset := uint64(x) - uint64(lo)
			if lo <= x && x <= hi && !slices.Contains(edges, offset) {
				edges = append(edges, offset)
			}
		}
		add(anchor)
		add(lo)
		add(hi)
		if anchor < hi {
			add(anchor + 1)
		}
		if anchor > lo {
			add(anchor - 1)
		}
		for _, c := range integerEdgeConstants() {
			// Reject constants that would wrap when converted to T.
			if x := T(c); int64(x) == c && (x < 0) == (c < 0) {
				add(x)
			}
		}
	}
	return NewGen(func(s *Source) T {
		return T(uint64(lo) + s.biasedAtom(width, toward, edges))
	})
}

func integerEdgeConstants() []int64 {
	return []int64{1, -1, 127, -128, 255, 32767, -32768, 65535, 2147483647, -2147483648, 4294967295}
}

// NonZero draws a nonzero integer, shrinking toward 1. Signed types use
// a two-way branch so the negative range can also shrink toward -1.
func NonZero[T integer]() Gen[T] {
	if ^T(0) > 0 {
		return IntegerRange(T(1), ^T(0))
	}
	lowest := T(1) << (reflect.TypeFor[T]().Bits() - 1)
	return OneOf(IntegerRange(T(1), ^lowest), IntegerRange(lowest, ^T(0)))
}

// Int draws across the machine's full signed int range.
func Int() Gen[int] { return IntRange(math.MinInt, math.MaxInt) }

// IntRange draws an int in [min, max].
func IntRange(min, max int) Gen[int] { return IntegerRange(min, max) }

// Uint draws across the machine's full unsigned int range.
func Uint() Gen[uint] { return UintRange(0, math.MaxUint) }

// UintRange draws a uint in [min, max].
func UintRange(min, max uint) Gen[uint] { return IntegerRange(min, max) }

// Int64 draws across the full signed 64-bit range.
func Int64() Gen[int64] { return Int64Range(math.MinInt64, math.MaxInt64) }

// Int64Range draws an int64 in [min, max].
func Int64Range(min, max int64) Gen[int64] { return IntegerRange(min, max) }

// Uint64 draws across the full unsigned 64-bit range.
func Uint64() Gen[uint64] { return Uint64Range(0, math.MaxUint64) }

// Uint64Range draws a uint64 in [min, max].
func Uint64Range(min, max uint64) Gen[uint64] { return IntegerRange(min, max) }
