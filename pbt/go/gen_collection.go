package pbt

import "reflect"

// Slice draws a fresh, non-nil slice with length in [min, max].
func Slice[T any](element Gen[T], min, max int) Gen[[]T] {
	return collection[T, int](element, min, max, nil)
}

// Bytes draws a byte slice with Tear's byte-specific boundary cases.
func Bytes(min, max int) Gen[[]byte] {
	return Slice(NewGen(func(s *Source) byte {
		return byte(s.biasedAtom(256, 0, []uint64{0, 255, 1, 127, 128}))
	}), min, max)
}

// UniqueSlice draws distinct elements in first-seen order. Scalar NaNs of
// the same type count as one value; other keys use Go equality.
func UniqueSlice[T comparable](element Gen[T], min, max int) Gen[[]T] {
	return UniqueSliceBy(element, func(v T) T { return v }, min, max)
}

// UniqueSliceBy keeps the first element per key. Sixteen consecutive duplicates
// end the draw, rejecting the trial if the minimum length has not been met.
func UniqueSliceBy[T any, K comparable](element Gen[T], key func(T) K, min, max int) Gen[[]T] {
	if key == nil {
		panic("pbt: UniqueSliceBy requires a key function")
	}
	return collection(element, min, max, key)
}

// Dictionary draws a key and value for every attempt, keeping the first value
// per key. Like all Go maps, iteration order is not deterministic.
func Dictionary[K comparable, V any](keys Gen[K], values Gen[V], min, max int) Gen[map[K]V] {
	type entry struct {
		key   K
		value V
	}
	pair := NewGen(func(s *Source) entry { return entry{keys.Draw(s), values.Draw(s)} })
	entries := UniqueSliceBy(pair, func(e entry) K { return e.key }, min, max)
	return Map(entries, func(items []entry) map[K]V {
		out := make(map[K]V, len(items))
		for _, e := range items {
			out[e.key] = e.value
		}
		return out
	})
}

// collection implements the §4.6 continuation protocol. A stop coin belongs
// only to the collection; a continue coin is the first atom of its element.
func collection[T any, K comparable](element Gen[T], lower, upper int, key func(T) K) Gen[[]T] {
	if lower < 0 || upper < lower {
		panic("pbt: invalid collection length bounds")
	}
	return NewGen(func(s *Source) []T {
		defer s.end(s.begin(spanCollection, s.position()))
		if lower > maxTapeSpans-len(s.spans) {
			panic(errTooLarge)
		}
		policy := s.lengthPolicy(upper - lower)
		items := []T{}
		var seen collectionKeys[K]
		duplicates := 0
		for len(items) < upper {
			start := s.position()
			if len(items) < lower {
				s.atom(1, 0)
			} else if !policy.more(s, len(items)-lower) {
				break
			}
			mark := len(s.labels)
			value := func() T {
				defer s.end(s.begin(spanElem, start))
				return element.Draw(s)
			}()
			if key != nil && seen.duplicate(key(value)) {
				s.labels = s.labels[:mark]
				duplicates++
				if duplicates == 16 {
					if len(items) < lower {
						panic(errFiltered)
					}
					break
				}
				continue
			}
			duplicates = 0
			items = append(items, value)
		}
		return items
	})
}

// Scalar NaNs are one key per float type, even for named float types.
// Go maps already consider -0 and +0 equal.
type collectionKeys[K comparable] struct {
	values map[K]bool
	nans   map[reflect.Type]bool
}

func (seen *collectionKeys[K]) duplicate(k K) bool {
	if k != k {
		typ := reflect.TypeOf(k)
		if typ.Kind() == reflect.Float32 || typ.Kind() == reflect.Float64 {
			if seen.nans == nil {
				seen.nans = make(map[reflect.Type]bool)
			}
			duplicate := seen.nans[typ]
			seen.nans[typ] = true
			return duplicate
		}
	}
	if seen.values == nil {
		seen.values = make(map[K]bool)
	}
	duplicate := seen.values[k]
	seen.values[k] = true
	return duplicate
}

type lengthPolicy struct {
	probability float64
	maxExtra    int
}

func (s *Source) lengthPolicy(extra int) lengthPolicy {
	if extra == 0 || s.mode != exploreMode {
		return lengthPolicy{}
	}
	if s.bias {
		switch s.rng.below(16) {
		case 0:
			return lengthPolicy{}
		case 1:
			return lengthPolicy{1, 1}
		case 2:
			return lengthPolicy{0.95, min(extra, 64)}
		}
	}
	avg := float64(min(8, extra))
	return lengthPolicy{avg / (avg + 1), extra}
}

func (p lengthPolicy) more(s *Source, extra int) bool {
	if s.mode != exploreMode {
		return s.atom(2, 0) == 1
	}
	if extra < p.maxExtra && s.rng.chance(p.probability) {
		s.record(1, 2, 0)
		return true
	}
	s.record(0, 2, 0)
	return false
}
