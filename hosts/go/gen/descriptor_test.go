package gen_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/gen"
)

func checkJSON(t *testing.T, d gen.Descriptor, want string) {
	t.Helper()
	got, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("generator JSON:\n got %s\nwant %s", got, want)
	}
}

// The wire shapes come from crates/tear-host/src/gen.rs and the engine's
// crates/tear-mbt-core/src/gen_desc.rs, not the property generator API.
func TestDescriptorJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		desc gen.Descriptor
		want string
	}{
		{"constant", gen.Constant("Add"), `{"kind":"const","value":"Add"}`},
		{"null", gen.Constant(nil), `{"kind":"const","value":null}`},
		{"bool", gen.Bool(), `{"kind":"bool"}`},
		{"int", gen.Int(0, 0), `{"kind":"int","min":0,"max":0}`},
		{"int64", gen.Int(math.MinInt64, math.MaxInt64), `{"kind":"int","min":-9223372036854775808,"max":9223372036854775807}`},
		{"unicode", gen.String(), `{"kind":"string","charset":"unicode"}`},
		{"alphanumeric", gen.Alphanumeric().MinLen(1).MaxLen(6), `{"kind":"string","charset":"alphanumeric","minLen":1,"maxLen":6}`},
		{"ascii", gen.ASCII().MaxLen(0), `{"kind":"string","charset":"ascii","maxLen":0}`},
		{"ascii printable", gen.ASCIIPrintable(), `{"kind":"string","charset":"ascii_printable"}`},
		{"element", gen.Element("a", nil, false, int64(9007199254740993)), `{"kind":"element","values":["a",null,false,9007199254740993]}`},
		{"oneOf", gen.OneOf(gen.Bool(), gen.Constant(1)), `{"kind":"oneOf","of":[{"kind":"bool"},{"kind":"const","value":1}]}`},
		{"frequency", gen.Frequency(gen.Weighted{Weight: 2, Gen: gen.Bool()}, gen.Weighted{Weight: 1, Gen: gen.Constant(0)}),
			`{"kind":"frequency","of":[{"weight":2,"gen":{"kind":"bool"}},{"weight":1,"gen":{"kind":"const","value":0}}]}`},
		{"option", gen.Option(gen.Bool()), `{"kind":"option","of":{"kind":"bool"}}`},
		{"array", gen.Array(gen.Bool()).MinLen(0), `{"kind":"array","of":{"kind":"bool"},"minLen":0}`},
		{"tuple", gen.Tuple(gen.Bool(), gen.Int(0, 1)), `{"kind":"tuple","of":[{"kind":"bool"},{"kind":"int","min":0,"max":1}]}`},
		{"object", gen.Object(map[string]gen.Descriptor{"op": gen.Constant("Add"), "n": gen.Int(1, 2)}),
			`{"kind":"object","fields":{"n":{"kind":"int","min":1,"max":2},"op":{"kind":"const","value":"Add"}}}`},
		{"integer keys", gen.Object(map[string]gen.Descriptor{"1": gen.Bool(), "0": gen.Constant(true)}, "1", "0"),
			`{"kind":"object","fields":{"0":{"kind":"const","value":true},"1":{"kind":"bool"}},"order":["1","0"]}`},
		{"automatic order", gen.Object(map[string]gen.Descriptor{"2": gen.Bool(), "10": gen.Bool(), "x": gen.Bool()}),
			`{"kind":"object","fields":{"10":{"kind":"bool"},"2":{"kind":"bool"},"x":{"kind":"bool"}},"order":["10","2","x"]}`},
		{"leading zero", gen.Object(map[string]gen.Descriptor{"01": gen.Bool()}), `{"kind":"object","fields":{"01":{"kind":"bool"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkJSON(t, tc.desc, tc.want) })
	}
}

func TestDescriptorSnapshotsInputs(t *testing.T) {
	value := map[string]int64{"id": math.MaxInt64}
	parts := []gen.Descriptor{gen.Constant(value), gen.Element(value)}
	fields := map[string]gen.Descriptor{"op": gen.Constant("note"), "args": gen.Tuple(parts...)}
	order := []string{"op", "args"}
	d := gen.Object(fields, order...)
	value["id"] = 0
	parts[0] = gen.Bool()
	delete(fields, "op")
	order[0] = "args"
	checkJSON(t, d, `{"kind":"object","fields":{"args":{"kind":"tuple","of":[{"kind":"const","value":{"id":9223372036854775807}},{"kind":"element","values":[{"id":9223372036854775807}]}]},"op":{"kind":"const","value":"note"}},"order":["op","args"]}`)
}

func TestLengthBoundsReturnCopies(t *testing.T) {
	base := gen.Array(gen.StringWith(gen.CharsetASCII))
	bounded := base.MaxLen(4).MinLen(2)
	checkJSON(t, base, `{"kind":"array","of":{"kind":"string","charset":"ascii"}}`)
	checkJSON(t, bounded.MaxLen(2), `{"kind":"array","of":{"kind":"string","charset":"ascii"},"minLen":2,"maxLen":2}`)
	checkJSON(t, bounded, `{"kind":"array","of":{"kind":"string","charset":"ascii"},"minLen":2,"maxLen":4}`)
}

func TestInvalidDescriptors(t *testing.T) {
	var zero gen.Descriptor
	if _, err := json.Marshal(zero); err == nil {
		t.Fatal("marshaled a zero Descriptor")
	}
	fields := map[string]gen.Descriptor{"a": gen.Bool(), "b": gen.Bool()}
	for _, tc := range []struct {
		name  string
		build func()
		want  string
	}{
		{"invalid constant", func() { gen.Constant(math.NaN()) }, "JSON"},
		{"invalid element", func() { gen.Element(1, make(chan int)) }, "JSON"},
		{"reversed range", func() { gen.Int(3, 2) }, "min"},
		{"unknown charset", func() { gen.StringWith("hex") }, "charset"},
		{"negative minimum", func() { gen.String().MinLen(-1) }, "MinLen"},
		{"negative maximum", func() { gen.Array(gen.Bool()).MaxLen(-1) }, "MaxLen"},
		{"reversed string bounds", func() { gen.String().MinLen(3).MaxLen(2) }, "minLen"},
		{"reversed array bounds", func() { gen.Array(gen.Bool()).MaxLen(0).MinLen(1) }, "maxLen"},
		{"minimum on bool", func() { gen.Bool().MinLen(1) }, "MinLen"},
		{"maximum on tuple", func() { gen.Tuple(gen.Bool()).MaxLen(1) }, "MaxLen"},
		{"empty element", func() { gen.Element() }, "Element"},
		{"empty oneOf", func() { gen.OneOf() }, "oneOf"},
		{"empty tuple", func() { gen.Tuple() }, "tuple"},
		{"empty frequency", func() { gen.Frequency() }, "Frequency"},
		{"zero weight", func() { gen.Frequency(gen.Weighted{Gen: gen.Bool()}) }, "weight"},
		{"empty object", func() { gen.Object(nil) }, "field"},
		{"invalid key", func() { gen.Object(map[string]gen.Descriptor{"\xff": gen.Bool()}) }, "UTF-8"},
		{"missing field", func() { gen.Object(fields, "a") }, "order"},
		{"unknown field", func() { gen.Object(fields, "a", "c") }, "unknown"},
		{"duplicate field", func() { gen.Object(fields, "a", "a") }, "repeats"},
		{"zero in oneOf", func() { gen.OneOf(gen.Bool(), zero) }, "zero Descriptor"},
		{"zero in option", func() { gen.Option(zero) }, "zero Descriptor"},
		{"zero in array", func() { gen.Array(zero) }, "zero Descriptor"},
		{"zero in frequency", func() { gen.Frequency(gen.Weighted{Weight: 1}) }, "zero Descriptor"},
		{"zero in object", func() { gen.Object(map[string]gen.Descriptor{"a": zero}) }, "zero Descriptor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if got := recover(); got == nil || !strings.Contains(fmt.Sprint(got), tc.want) {
					t.Fatalf("got panic %v, want panic containing %q", got, tc.want)
				}
			}()
			tc.build()
		})
	}
}
