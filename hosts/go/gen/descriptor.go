// Package gen builds JSON generator descriptions for TearHost model tests.
// The engine draws action arguments from its own tape for replay and shrinking;
// these builders never sample values in Go.
//
//	add := gen.Object(map[string]gen.Descriptor{
//		"op":  gen.Constant("Add"),
//		"n":   gen.Int(1, 5),
//		"tag": gen.Option(gen.Alphanumeric().MaxLen(8)),
//	}, "op", "n", "tag")
//
// Invalid builder arguments panic: a malformed generator is a test definition
// error, not a failing trial.
package gen

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"unicode/utf8"
)

// Descriptor is an immutable model generator description. Use a builder such
// as Int or Object; the zero value is not a generator.
type Descriptor struct {
	node any
}

// MarshalJSON encodes the description itself, without a surrounding choice.
func (d Descriptor) MarshalJSON() ([]byte, error) {
	if d.node == nil {
		return nil, errors.New("gen: zero Descriptor")
	}
	return json.Marshal(d.node)
}

func (d Descriptor) child() any {
	if d.node == nil {
		panic("gen: zero Descriptor")
	}
	return d.node
}

// Snapshot arbitrary Go values once, without rounding integers through float64.
func constantJSON(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Errorf("gen: cannot encode constant as JSON: %w", err))
	}
	return data
}

// Constant always yields the given JSON value, including nil for null. It
// consumes no choices on the engine's tape.
func Constant(value any) Descriptor {
	return Descriptor{struct {
		Kind  string          `json:"kind"`
		Value json.RawMessage `json:"value"`
	}{"const", constantJSON(value)}}
}

// Bool draws true or false.
func Bool() Descriptor {
	return Descriptor{struct {
		Kind string `json:"kind"`
	}{"bool"}}
}

// Int draws a signed 64-bit integer in the inclusive range [min, max].
func Int(min, max int64) Descriptor {
	if min > max {
		panic(fmt.Sprintf("gen.Int: min %d exceeds max %d", min, max))
	}
	return Descriptor{struct {
		Kind string `json:"kind"`
		Min  int64  `json:"min"`
		Max  int64  `json:"max"`
	}{"int", min, max}}
}

// Charset selects one of the engine's four string character sets.
type Charset string

const (
	CharsetUnicode        Charset = "unicode"
	CharsetAlphanumeric   Charset = "alphanumeric"
	CharsetASCII          Charset = "ascii"
	CharsetASCIIPrintable Charset = "ascii_printable"
)

// Only strings and arrays support length bounds. Pointers distinguish an
// explicit zero from an omitted bound, which uses the engine's default.
type sequence struct {
	Kind    string  `json:"kind"`
	Charset Charset `json:"charset,omitempty"`
	Of      any     `json:"of,omitempty"`
	MinLen  *int    `json:"minLen,omitempty"`
	MaxLen  *int    `json:"maxLen,omitempty"`
}

// String draws a Unicode string, by default 0 to 64 runes long.
func String() Descriptor { return StringWith(CharsetUnicode) }

// StringWith draws a string from charset. Lengths count runes, not bytes.
func StringWith(charset Charset) Descriptor {
	switch charset {
	case CharsetUnicode, CharsetAlphanumeric, CharsetASCII, CharsetASCIIPrintable:
		return Descriptor{sequence{Kind: "string", Charset: charset}}
	default:
		panic(fmt.Sprintf("gen.StringWith: unknown charset %q", charset))
	}
}

// Alphanumeric draws a string of ASCII letters and digits.
func Alphanumeric() Descriptor { return StringWith(CharsetAlphanumeric) }

// ASCII draws an ASCII string, including control characters.
func ASCII() Descriptor { return StringWith(CharsetASCII) }

// ASCIIPrintable draws a string of printable ASCII characters.
func ASCIIPrintable() Descriptor { return StringWith(CharsetASCIIPrintable) }

// Array draws each item from elem, with a default length of 0 to 32 items.
func Array(elem Descriptor) Descriptor {
	return Descriptor{sequence{Kind: "array", Of: elem.child()}}
}

// MinLen returns a copy with an inclusive minimum string or array length.
func (d Descriptor) MinLen(n int) Descriptor {
	s, ok := d.node.(sequence)
	if !ok || n < 0 {
		panic("gen.MinLen: expected a string or array and a non-negative length")
	}
	s.MinLen = &n
	return s.descriptor()
}

// MaxLen returns a copy with an inclusive maximum string or array length.
func (d Descriptor) MaxLen(n int) Descriptor {
	s, ok := d.node.(sequence)
	if !ok || n < 0 {
		panic("gen.MaxLen: expected a string or array and a non-negative length")
	}
	s.MaxLen = &n
	return s.descriptor()
}

func (s sequence) descriptor() Descriptor {
	if s.MinLen != nil && s.MaxLen != nil && *s.MinLen > *s.MaxLen {
		panic(fmt.Sprintf("gen: minLen %d exceeds maxLen %d", *s.MinLen, *s.MaxLen))
	}
	return Descriptor{s}
}

// Element draws one of the supplied JSON values, e.g. Element("a", "b").
// Use OneOf instead to choose among generators.
func Element(values ...any) Descriptor {
	if len(values) == 0 {
		panic("gen.Element: expected at least one value")
	}
	return Descriptor{struct {
		Kind   string          `json:"kind"`
		Values json.RawMessage `json:"values"`
	}{"element", constantJSON(values)}}
}

type composite struct {
	Kind string `json:"kind"`
	Of   any    `json:"of"`
}

// Option draws either null or a value from inner.
func Option(inner Descriptor) Descriptor {
	return Descriptor{composite{"option", inner.child()}}
}

// OneOf chooses among one or more generators with equal weight.
func OneOf(branches ...Descriptor) Descriptor {
	return descriptorList("oneOf", branches)
}

// Tuple draws a fixed-length array with one value from each part in order.
func Tuple(parts ...Descriptor) Descriptor {
	return descriptorList("tuple", parts)
}

func descriptorList(kind string, parts []Descriptor) Descriptor {
	if len(parts) == 0 {
		panic(fmt.Sprintf("gen: %s needs at least one generator", kind))
	}
	of := make([]any, len(parts))
	for i, part := range parts {
		of[i] = part.child()
	}
	return Descriptor{composite{kind, of}}
}

// Weighted is a Frequency branch with a strictly positive relative weight.
type Weighted struct {
	Weight uint32
	Gen    Descriptor
}

// Frequency chooses one of the generators in proportion to its weight.
func Frequency(branches ...Weighted) Descriptor {
	if len(branches) == 0 {
		panic("gen.Frequency: expected at least one branch")
	}
	type branch struct {
		Weight uint32 `json:"weight"`
		Gen    any    `json:"gen"`
	}
	of := make([]branch, len(branches))
	for i, b := range branches {
		if b.Weight == 0 {
			panic(fmt.Sprintf("gen.Frequency: branch %d needs a weight of at least 1", i))
		}
		of[i] = branch{b.Weight, b.Gen.child()}
	}
	return Descriptor{composite{"frequency", of}}
}

// JSON consumers may reorder integer-like keys. Match tear_host::g::object.
var integerKey = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// Object draws a non-empty object field by field. By default the draw order
// is lexical (encoding/json's map key order), never Go map iteration order.
// To specify the tape order explicitly, list each field name exactly once.
func Object(fields map[string]Descriptor, order ...string) Descriptor {
	if len(fields) == 0 {
		panic("gen.Object: expected at least one field")
	}
	nodes := make(map[string]any, len(fields))
	hasIntegerKey := false
	for name, field := range fields {
		if !utf8.ValidString(name) {
			panic("gen.Object: field name is not valid UTF-8")
		}
		nodes[name] = field.child()
		hasIntegerKey = hasIntegerKey || integerKey.MatchString(name)
	}
	if order != nil {
		if len(order) != len(fields) {
			panic("gen.Object: order must list every field")
		}
		seen := make(map[string]bool, len(order))
		for _, name := range order {
			if _, ok := fields[name]; !ok {
				panic(fmt.Sprintf("gen.Object: order names unknown field %q", name))
			}
			if seen[name] {
				panic(fmt.Sprintf("gen.Object: order repeats field %q", name))
			}
			seen[name] = true
		}
		order = slices.Clone(order)
	} else if hasIntegerKey {
		order = slices.Sorted(maps.Keys(fields))
	}
	return Descriptor{struct {
		Kind   string         `json:"kind"`
		Fields map[string]any `json:"fields"`
		Order  []string       `json:"order,omitempty"`
	}{"object", nodes, order}}
}
