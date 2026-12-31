package pbt

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"slices"
	"testing"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

func readGeneratorFixture(t *testing.T, path string, out any) {
	t.Helper()
	b, err := os.ReadFile("../spec/" + path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

type generatorFixtureTape struct {
	Atoms []struct {
		Value  uint64 `json:"value,string"`
		Width  uint64 `json:"width,string"`
		Toward uint64 `json:"shrinkToward,string"`
	}
	Spans []struct {
		Kind       string
		Start, End uint32
	}
}

func (t generatorFixtureTape) words() []uint64 {
	var words []uint64
	for _, a := range t.Atoms {
		words = append(words, a.Value, a.Width, a.Toward)
	}
	return words
}

func (t generatorFixtureTape) spans() []core.Span {
	var spans []core.Span
	for _, span := range t.Spans {
		kind := slices.Index([]string{"arg", "collection", "elem", "alt", "custom"}, span.Kind)
		spans = append(spans, core.Span{Kind: uint8(kind), Start: span.Start, End: span.End})
	}
	return spans
}

func TestGeneratorFixtures(t *testing.T) {
	var fixtures struct {
		Cases []struct {
			ID, Mode, ExpectedStatus string
			Seed                     uint64 `json:"seed,string"`
			Bias                     bool
			InputTape, ExpectedTape  generatorFixtureTape
			Generator                fixtureGenerator
			ExpectedValue            any
		}
	}
	readGeneratorFixture(t, "fixtures/generators/core.json", &fixtures)
	if len(fixtures.Cases) == 0 {
		t.Fatal("no generator cases")
	}
	for _, tc := range fixtures.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			g := tc.Generator.build()
			var src *Source
			switch tc.Mode {
			case "seed":
				src = exploreSource(nil, tc.Seed)
				src.bias = tc.Bias
			case "tape":
				src = replaySource(tc.InputTape.words(), nil)
			default:
				t.Fatalf("unknown mode %q", tc.Mode)
			}
			if tc.ExpectedStatus == "rejected" {
				defer func() {
					if got := recover(); got != errFiltered {
						t.Errorf("got %v, want errFiltered", got)
					}
				}()
				g.Draw(src)
				return
			}
			if tc.ExpectedStatus != "ok" {
				t.Fatalf("unknown status %q", tc.ExpectedStatus)
			}
			if obj, ok := tc.ExpectedValue.(map[string]any); ok {
				delete(obj, "approx")
			}
			want, err := json.Marshal(tc.ExpectedValue)
			if err != nil {
				t.Fatal(err)
			}
			check := func(s *Source) {
				t.Helper()
				got, err := json.Marshal(g.Draw(s))
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Errorf("got %s, want %s", got, want)
				}
				words, spans := s.tape()
				if !slices.Equal(words, tc.ExpectedTape.words()) {
					t.Errorf("got atoms %v, want %v", words, tc.ExpectedTape.words())
				}
				if !slices.Equal(spans, tc.ExpectedTape.spans()) {
					t.Errorf("got spans %v, want %v", spans, tc.ExpectedTape.spans())
				}
			}
			check(src)
			check(replaySource(tc.ExpectedTape.words(), nil))
		})
	}
}

// Only the test adapter is dynamically typed. Compile the fixture DSL into the
// same public Go generators used by application properties.
type fixtureGenerator struct {
	Kind, Bind, Name                 string
	Min, Max, Origin, Value          any
	P                                float64
	MinLen, MaxLen, MaxTries         int
	MaxDepth                         *int
	Charset                          Charset
	AllowNaN, AllowInfinity, Enabled bool
	AllowNegZero                     *bool
	Weight                           uint32
	Pred                             struct {
		Op       string
		Mod, Rem int
	}
	Elem, Gen, Base        *fixtureGenerator
	Options, Fields, Items []fixtureGenerator
	Values                 []any
}

func fixtureAny[T any](g Gen[T]) Gen[any] { return Map(g, func(v T) any { return v }) }

func (f fixtureGenerator) build() Gen[any] {
	switch f.Kind {
	case "constant":
		return Constant(f.Value)
	case "constantFrom":
		return ConstantFrom(f.Values...)
	case "bool":
		return fixtureAny(Bool(f.P))
	case "int":
		lo, hi := int(f.Min.(float64)), int(f.Max.(float64))
		if f.Origin != nil {
			return fixtureAny(IntegerRange(lo, hi, int(f.Origin.(float64))))
		}
		return fixtureAny(IntRange(lo, hi))
	case "int64", "uint64", "int128", "uint128":
		return f.integer(false)
	case "float64", "float32":
		opt := FloatOptions{AllowNaN: f.AllowNaN, AllowInfinity: f.AllowInfinity, NoNegativeZero: f.AllowNegZero != nil && !*f.AllowNegZero}
		lo, hi := fixtureBound(f.Min), fixtureBound(f.Max)
		if f.Kind == "float32" {
			return Map(Float32Range(float32(lo), float32(hi), opt), func(x float32) any { return fixtureFloat(float64(x)) })
		}
		return Map(Float64Range(lo, hi, opt), fixtureFloat)
	case "bytes":
		return Map(Bytes(f.MinLen, f.MaxLen), func(b []byte) any { return map[string]string{"$bytes": fmt.Sprintf("%x", b)} })
	case "string":
		return fixtureAny(String(f.MinLen, f.MaxLen, f.Charset))
	case "array":
		return fixtureAny(Slice(f.Elem.build(), f.MinLen, f.MaxLen))
	case "set":
		return fixtureAny(UniqueSlice(f.Elem.build(), f.MinLen, f.MaxLen))
	case "tuple":
		var items []Gen[any]
		for _, item := range f.Items {
			if item.Kind == "int64" || item.Kind == "uint64" {
				items = append(items, item.integer(true))
			} else {
				items = append(items, item.build())
			}
		}
		return Record(func(s *Source) any {
			out := make([]any, len(items))
			for i, item := range items {
				out[i] = item.Draw(s)
			}
			return out
		})
	case "record":
		return Record(func(s *Source) any {
			out := make(map[string]any)
			for _, field := range f.Fields {
				out[field.Name] = field.Gen.build().Draw(s)
			}
			return out
		})
	case "oneOf":
		var options []Gen[any]
		for _, o := range f.Options {
			options = append(options, o.build())
		}
		return OneOf(options...)
	case "frequency":
		var options []Weighted[any]
		for _, o := range f.Options {
			options = append(options, Weighted[any]{o.Weight, o.Gen.build()})
		}
		return Frequency(options...)
	case "edges":
		return Edges(f.Gen.build(), f.Enabled)
	case "label":
		return Label(f.Name, f.Gen.build())
	case "withLabels":
		inner := f.Gen.build()
		return NewGen(func(s *Source) any {
			value := inner.Draw(s)
			return map[string]any{"value": value, "labels": append([]string{}, s.labels...)}
		})
	case "filter":
		if f.Pred.Op != "modEq" {
			panic(f.Pred.Op)
		}
		return Filter(f.Gen.build(), func(v any) bool { return v.(int)%f.Pred.Mod == f.Pred.Rem }, f.MaxTries)
	case "flatMap":
		return FlatMap(f.Gen.build(), func(x any) Gen[any] {
			n := x.(int)
			switch f.Bind {
			case "repeatLen":
				return Map(Slice(f.Elem.build(), n, n), func(items []any) any { return map[string]any{"n": n, "items": items} })
			case "rangeFromFirst":
				return Map(IntRange(n, n+100), func(y int) any { return []int{n, y} })
			default:
				panic(f.Bind)
			}
		})
	case "recursive":
		var depth []int
		if f.MaxDepth != nil {
			depth = append(depth, *f.MaxDepth)
		}
		return Recursive(f.Base.build(), func(sub Gen[any]) Gen[any] {
			return NewGen(func(s *Source) any { return map[string]any{"branch": []any{sub.Draw(s), sub.Draw(s)}} })
		}, depth...)
	case "nonZeroI8":
		return fixtureAny(NonZero[int8]())
	case "nonZeroI16":
		return fixtureAny(NonZero[int16]())
	case "nonZeroI32":
		return fixtureAny(NonZero[int32]())
	case "nonZeroI64":
		return Map(NonZero[int64](), func(v int64) any { return fixtureSmallInt(big.NewInt(v), true) })
	case "nonZeroU8":
		return fixtureAny(NonZero[uint8]())
	case "nonZeroU16":
		return fixtureAny(NonZero[uint16]())
	case "nonZeroU32":
		return fixtureAny(NonZero[uint32]())
	case "nonZeroU64":
		return Map(NonZero[uint64](), func(v uint64) any { return fixtureSmallInt(new(big.Int).SetUint64(v), true) })
	case "nonZeroI128":
		limit := new(big.Int).Lsh(big.NewInt(1), 127)
		lo := new(big.Int).Neg(limit)
		hi := new(big.Int).Sub(limit, big.NewInt(1))
		return Map(OneOf(Int128Range(big.NewInt(1), hi), Int128Range(lo, big.NewInt(-1))), fixtureBigInt)
	case "nonZeroU128":
		limit := new(big.Int).Lsh(big.NewInt(1), 128)
		return Map(Uint128Range(big.NewInt(1), limit.Sub(limit, big.NewInt(1))), fixtureBigInt)
	default:
		panic("unknown fixture generator: " + f.Kind)
	}
}

func (f fixtureGenerator) integer(nested bool) Gen[any] {
	parse := func(v any) *big.Int {
		n, ok := new(big.Int).SetString(v.(string), 10)
		if !ok {
			panic(v)
		}
		return n
	}
	lo, hi := parse(f.Min), parse(f.Max)
	var origin []*big.Int
	if f.Origin != nil {
		origin = append(origin, parse(f.Origin))
	}
	switch f.Kind {
	case "int64":
		return Map(Int64Range(lo.Int64(), hi.Int64()), func(v int64) any { return fixtureSmallInt(big.NewInt(v), nested) })
	case "uint64":
		return Map(Uint64Range(lo.Uint64(), hi.Uint64()), func(v uint64) any { return fixtureSmallInt(new(big.Int).SetUint64(v), nested) })
	case "int128":
		return Map(Int128Range(lo, hi, origin...), fixtureBigInt)
	default:
		return Map(Uint128Range(lo, hi, origin...), fixtureBigInt)
	}
}

func fixtureBigInt(v *big.Int) any { return map[string]string{"$int": v.String()} }

func fixtureSmallInt(v *big.Int, nested bool) any {
	if nested && v.BitLen() <= 53 {
		return v.Int64()
	}
	return fixtureBigInt(v)
}

func fixtureBound(v any) float64 {
	if x, ok := v.(float64); ok {
		return x
	}
	if v.(map[string]any)["$float"] == "-0.0" {
		return math.Copysign(0, -1)
	}
	panic(v)
}

func fixtureFloat(x float64) any {
	switch {
	case math.IsNaN(x):
		return map[string]string{"$float": "NaN"}
	case math.IsInf(x, 0):
		return map[string]string{"$float": fmt.Sprint(x)}
	case x == 0 && math.Signbit(x):
		return map[string]string{"$float": "-0.0"}
	default:
		return map[string]string{"$floatBits": fmt.Sprintf("%016x", math.Float64bits(x))}
	}
}
