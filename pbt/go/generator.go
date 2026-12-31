package pbt

import (
	"math"
	"slices"
)

// Gen draws values of T from a trial's choice stream. The zero value is invalid.
type Gen[T any] struct {
	draw func(*Source) T
}

// NewGen builds a generator. Draw all randomness from the supplied Source via
// Gen.Draw; the same choices must produce the same value during replay.
func NewGen[T any](draw func(*Source) T) Gen[T] {
	if draw == nil {
		panic("pbt: NewGen requires a draw function")
	}
	return Gen[T]{draw: draw}
}

// Draw generates one value. Only outermost calls add a property argument span.
func (g Gen[T]) Draw(s *Source) T {
	if g.draw == nil {
		panic("pbt: uninitialized generator")
	}
	if !s.inArg {
		arg := s.begin(spanArg, s.position())
		s.inArg = true
		defer func() {
			s.end(arg)
			s.inArg = false
		}()
	}
	return g.draw(s)
}

// Constant consumes no choices. Reference values are shared, not copied.
func Constant[T any](value T) Gen[T] {
	return NewGen(func(*Source) T { return value })
}

// Map transforms a generated value without changing its tape.
func Map[A, B any](g Gen[A], transform func(A) B) Gen[B] {
	return NewGen(func(s *Source) B { return transform(g.Draw(s)) })
}

// Record groups the fields drawn by build into one custom shrink span.
func Record[T any](build func(*Source) T) Gen[T] {
	return NewGen(func(s *Source) T {
		defer s.end(s.begin(spanCustom, s.position()))
		return build(s)
	})
}

// FlatMap draws a dependent generator, shrinking both draws together.
func FlatMap[A, B any](g Gen[A], bind func(A) Gen[B]) Gen[B] {
	return NewGen(func(s *Source) B {
		defer s.end(s.begin(spanAlt, s.position()))
		return bind(g.Draw(s)).Draw(s)
	})
}

// Filter tries g up to maxTries times (default 16), then rejects this trial.
func Filter[T any](g Gen[T], accept func(T) bool, maxTries ...int) Gen[T] {
	tries := optionalArg(maxTries, 16)
	if tries < 1 {
		panic("pbt: Filter requires a positive retry limit")
	}
	attempt := func(s *Source) T {
		defer s.end(s.begin(spanAlt, s.position()))
		return g.Draw(s)
	}
	return NewGen(func(s *Source) T {
		for range tries {
			mark := len(s.labels)
			value := attempt(s)
			if accept(value) {
				return value
			}
			s.labels = s.labels[:mark]
		}
		panic(errFiltered)
	})
}

// Edges switches exploration's edge bias for g only; the innermost setting wins.
func Edges[T any](g Gen[T], enabled bool) Gen[T] {
	return NewGen(func(s *Source) T {
		previous := s.bias
		s.bias = enabled && s.mode == exploreMode
		defer func() { s.bias = previous }()
		return g.Draw(s)
	})
}

// Label records name on the trial source after a successful draw of g.
func Label[T any](name string, g Gen[T]) Gen[T] {
	return NewGen(func(s *Source) T {
		value := g.Draw(s)
		s.labels = append(s.labels, name)
		return value
	})
}

// OneOf picks uniformly among branches, shrinking toward the first.
func OneOf[T any](branches ...Gen[T]) Gen[T] {
	if len(branches) == 0 {
		panic("pbt: OneOf requires at least one branch")
	}
	branches = slices.Clone(branches)
	return NewGen(func(s *Source) T {
		defer s.end(s.begin(spanAlt, s.position()))
		return branches[s.atom(uint64(len(branches)), 0)].Draw(s)
	})
}

// ConstantFrom picks one fixed value, shrinking toward the first.
func ConstantFrom[T any](values ...T) Gen[T] {
	branches := make([]Gen[T], len(values))
	for i, value := range values {
		branches[i] = Constant(value)
	}
	return OneOf(branches...)
}

// Weighted is a Frequency branch with a strictly positive exploration weight.
type Weighted[T any] struct {
	Weight uint32
	Gen    Gen[T]
}

// Frequency selects by weight but records only the branch index, so shrinking
// favors earlier branches regardless of weight.
func Frequency[T any](branches ...Weighted[T]) Gen[T] {
	if len(branches) == 0 {
		panic("pbt: Frequency requires at least one branch")
	}
	branches = slices.Clone(branches)
	weights := make([]uint32, len(branches))
	var total uint64
	for i, b := range branches {
		if b.Weight == 0 || math.MaxUint64-total < uint64(b.Weight) {
			panic("pbt: Frequency requires positive weights with a uint64 sum")
		}
		weights[i] = b.Weight
		total += uint64(b.Weight)
	}
	return NewGen(func(s *Source) T {
		defer s.end(s.begin(spanAlt, s.position()))
		width := uint64(len(branches))
		var index uint64
		if s.mode == exploreMode {
			index = s.record(uint64(s.rng.weightedIndex(weights, total)), width, 0)
		} else {
			index = s.atom(width, 0)
		}
		return branches[index].Gen.Draw(s)
	})
}

// Option generates nil one time in five, otherwise a pointer to a fresh draw.
func Option[T any](g Gen[T]) Gen[*T] {
	return Frequency(Weighted[*T]{1, Constant[*T](nil)}, Weighted[*T]{4, Map(g, func(v T) *T { return &v })})
}

// Recursive grows trees by choosing base or extend in a 3:1 ratio. At the
// depth limit (default 5) it draws base directly, without a branch choice.
func Recursive[T any](base Gen[T], extend func(Gen[T]) Gen[T], maxDepth ...int) Gen[T] {
	depth := optionalArg(maxDepth, 5)
	if depth < 0 {
		panic("pbt: Recursive requires nonnegative depth")
	}
	if depth == 0 {
		return base
	}
	step := NewGen(func(s *Source) T {
		return extend(Recursive(base, extend, depth-1)).Draw(s)
	})
	return Frequency(Weighted[T]{3, base}, Weighted[T]{1, step})
}

func optionalArg[T any](args []T, fallback T) T {
	switch len(args) {
	case 0:
		return fallback
	case 1:
		return args[0]
	default:
		panic("pbt: expected at most one optional argument")
	}
}
