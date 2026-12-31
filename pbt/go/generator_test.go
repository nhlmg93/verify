package pbt

import (
	"math"
	"math/big"
	"slices"
	"testing"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

func generatorPanic(fn func()) (caught any) {
	defer func() { caught = recover() }()
	fn()
	return nil
}

func TestGeneratorInvalidConfiguration(t *testing.T) {
	for name, build := range map[string]func(){
		"reversed":    func() { IntRange(2, 1) },
		"origin":      func() { IntegerRange[uint64](1, math.MaxUint64, 0) },
		"length":      func() { Slice(Bool(), -1, 10) },
		"probability": func() { Bool(math.NaN()) },
		"float":       func() { Float64Range(0, math.Inf(1)) },
		"charset":     func() { Rune("bad charset") },
		"weight":      func() { Frequency(Weighted[int]{0, Int()}) },
		"no choices":  func() { OneOf[string]() },
		"no attempts": func() { Filter(Int(), func(int) bool { return true }, 0) },
		"wide":        func() { Uint128Range(big.NewInt(0), new(big.Int).Lsh(big.NewInt(1), 128)) },
	} {
		t.Run(name, func(t *testing.T) {
			if got := generatorPanic(build); got == nil || got == errFiltered || got == errTooLarge {
				t.Fatalf("expected configuration panic, got %v", got)
			}
		})
	}
}

func TestGeneratorAbortLimits(t *testing.T) {
	filter := Filter(Label("discarded", Bool()), func(bool) bool { return false })
	s := exploreSource(nil, 0)
	if got := generatorPanic(func() { Edges(filter, false).Draw(s) }); got != errFiltered {
		t.Fatalf("got %v, want errFiltered", got)
	}
	if !s.bias || len(s.labels) != 0 || s.position() != 16 || len(s.spans) != 17 || s.spans[0].End != 16 {
		t.Fatalf("failed to restore after filter: %+v", s)
	}

	// No atoms are needed to hit the span limit. Overflow must take
	// precedence over rejection even on the last attempt.
	s = replaySource(nil, nil)
	many := Filter(Constant(1), func(int) bool { return false }, maxTapeSpans)
	if got := generatorPanic(func() { many.Draw(s) }); got != errTooLarge || len(s.spans) != maxTapeSpans {
		t.Fatalf("span limit: got %v, %d spans", got, len(s.spans))
	}
	s = replaySource(nil, nil)
	tooMany := NewGen(func(s *Source) int {
		g := Bool(1)
		for range maxTapeAtoms + 1 {
			g.Draw(s)
		}
		return 0
	})
	if got := generatorPanic(func() { tooMany.Draw(s) }); got != errTooLarge || s.position() != maxTapeAtoms {
		t.Fatalf("atom limit: got %v, %d atoms", got, s.position())
	}
	if got := generatorPanic(func() { Bytes(math.MaxInt, math.MaxInt).Draw(replaySource(nil, nil)) }); got != errTooLarge {
		t.Fatalf("oversize length: %v", got)
	}
}

func TestGeneratorIntegerBoundaries(t *testing.T) {
	for _, offset := range []uint64{0, 1, 1<<63 - 1, 1 << 63, math.MaxUint64} {
		s := replaySource([]uint64{offset, 0, 1 << 63, offset, 0, 0}, nil)
		if got := Int64().Draw(s); got != int64(offset^1<<63) {
			t.Fatalf("signed offset %d: %d", offset, got)
		}
		if got := Uint64().Draw(s); got != offset {
			t.Fatalf("unsigned offset %d: %d", offset, got)
		}
		_, spans := s.tape()
		if !slices.Equal(spans, []core.Span{{Kind: 0, Start: 0, End: 1}, {Kind: 0, Start: 1, End: 2}}) {
			t.Fatalf("wrong argument spans: %v", spans)
		}
	}
	// Changing the anchor, even with identical width, must replay the rank
	// rather than the old offset. Rank 2 around 4 is 3; around 0 it is 2.
	s := replaySource([]uint64{3, 6, 4}, nil)
	if got := IntegerRange[uint8](5, 10).Draw(s); got != 7 {
		t.Fatalf("replayed offset, not rank: %d", got)
	}
	if got := IntegerRange[int8](-128, 127, -128).Draw(s); got != -128 {
		t.Fatalf("missing origin on overrun: %d", got)
	}
	if got := IntegerRange[uint64](0, math.MaxUint64, math.MaxUint64).Draw(s); got != math.MaxUint64 {
		t.Fatalf("full-range origin: %d", got)
	}
}

func TestGeneratorIntegerBiasCoin(t *testing.T) {
	for coin := uint64(0); coin < 8; coin++ {
		s := exploreSource([]uint64{coin, 42}, 0)
		// Uint64 has nine distinct edges: 42 % 9 == 6 selects 65535.
		want := uint64(42)
		if coin == 0 {
			want = 65535
		}
		if got := Uint64().Draw(s); got != want {
			t.Fatalf("coin %d: got %d, want %d", coin, got, want)
		}
		if !slices.Equal(s.atoms, []uint64{want, 0, 0}) {
			t.Fatalf("bias leaked onto tape: %v", s.atoms)
		}
	}
}

func TestGeneratorConcurrentReuse(t *testing.T) {
	branches := []Gen[uint]{Uint(), UintRange(1, 100)}
	g := Slice(OneOf(branches...), 24, 24)
	want := g.Draw(exploreSource(nil, 42))
	branches[0] = Constant(uint(0)) // the generator owns a copy of the list
	for range 8 {
		t.Run("independent source", func(t *testing.T) {
			t.Parallel()
			if got := g.Draw(exploreSource(nil, 42)); !slices.Equal(got, want) {
				t.Fatalf("shared generator state: %v, want %v", got, want)
			}
		})
	}
}

func TestGeneratorOption(t *testing.T) {
	g := Option(IntRange(8, 8))
	if g.Draw(replaySource(nil, nil)) != nil {
		t.Fatal("Option must shrink to nil")
	}
	s := exploreSource([]uint64{4}, 0)
	if v := g.Draw(s); v == nil || *v != 8 || !slices.Equal(s.atoms, []uint64{1, 2, 0, 0, 1, 0}) {
		t.Fatalf("expected branch index, not weight ticket: %v, %v", v, s.atoms)
	}
}

func TestGeneratorWideIntegerOwnership(t *testing.T) {
	lo := new(big.Int).Lsh(big.NewInt(1), 100)
	hi := new(big.Int).Add(lo, big.NewInt(4))
	g := Uint128Range(lo, hi, hi)
	want := hi.String()
	lo.SetInt64(0)
	hi.SetInt64(1)
	first := g.Draw(replaySource(nil, nil))
	if first.String() != want {
		t.Fatalf("generator retained caller bounds: %s", first)
	}
	first.SetInt64(2)
	if v := g.Draw(replaySource(nil, nil)); v.String() != want {
		t.Fatalf("generator shared result: %s", v)
	}
}

func TestGeneratorFloatEdgeReplay(t *testing.T) {
	opt := FloatOptions{AllowNaN: true, AllowInfinity: true}
	for _, bounds := range [][2]float64{
		{-math.MaxFloat64, math.MaxFloat64}, {-1, -0.5}, {2.125, 17.0}, {0, 0},
		{-math.SmallestNonzeroFloat64, math.SmallestNonzeroFloat64}, {0.125, 1.5},
	} {
		g := Float64Range(bounds[0], bounds[1], opt)
		for i := uint64(64); i < 96; i++ {
			s := exploreSource([]uint64{0, i}, 0) // force each edge candidate
			bits := math.Float64bits(g.Draw(s))
			atoms, _ := s.tape()
			if got := math.Float64bits(g.Draw(replaySource(atoms, nil))); got != bits {
				t.Fatalf("bounds %v, atoms %v: got %x, want %x", bounds, atoms, got, bits)
			}
		}
	}
	if bits := math.Float32bits(Float32(opt).Draw(replaySource([]uint64{4, 5, 0}, nil))); bits != 0x7fc00000 {
		t.Fatalf("noncanonical binary32 NaN: %x", bits)
	}
	if bits := math.Float64bits(Float64(opt).Draw(replaySource([]uint64{4, 5, 0}, nil))); bits != 0x7ff8000000000000 {
		t.Fatalf("noncanonical binary64 NaN: %x", bits)
	}
}

func TestGeneratorCharacterTable(t *testing.T) {
	var data struct {
		Charsets map[Charset]struct {
			Total    uint64
			Segments []struct {
				Start, End rune
				Offset     uint64 `json:"rank_offset"`
			}
		}
	}
	readGeneratorFixture(t, "data/char_table.json", &data)
	for charset, table := range data.Charsets {
		if charset.size() != table.Total {
			t.Fatalf("wrong size for %q", charset)
		}
		for _, segment := range table.Segments {
			for _, cp := range []rune{segment.Start, segment.End} {
				rank := segment.Offset + uint64(cp-segment.Start)
				if got := runeAtRank(rank); got != cp {
					t.Fatalf("%s rank %d: got %U, want %U", charset, rank, got, cp)
				}
			}
		}
	}
}

func TestGeneratorDuplicateKeys(t *testing.T) {
	// A discarded duplicate still draws its value. The first value wins;
	// only labels for accepted keys reach the property.
	s := replaySource([]uint64{0, 1, 0, 0, 2, 0, 1, 2, 0, 0, 1, 0, 0, 2, 0, 0, 2, 0, 0, 1, 0, 1, 2, 0, 0, 2, 0}, nil)
	d := Dictionary(Bool(), Label("value", Bool()), 2, 2).Draw(s)
	if len(d) != 2 || !d[false] || d[true] || len(s.labels) != 2 || s.position() != 9 {
		t.Fatalf("got %v, labels %v, atoms %v", d, s.labels, s.atoms)
	}
	if got := generatorPanic(func() { UniqueSlice(Constant(math.NaN()), 2, 2).Draw(replaySource(nil, nil)) }); got != errFiltered {
		t.Fatalf("NaN not deduplicated: %v", got)
	}
}
