package core

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// ABI v2: aligned words followed by a byte-packed little-endian message.
// See crates/tear-pbt-ffi/src/codec.rs.
type output struct {
	words []uint64
	msg   []byte
}

func (o output) text() (string, error) {
	if len(o.words) != 0 {
		return "", errors.New("tear-pbt: unexpected words in text output")
	}
	d := decoder{buf: o.msg}
	s := d.str()
	return s, d.finish()
}

func (o output) failure(op string) error {
	s, err := o.text()
	if err != nil {
		return fmt.Errorf("tear-pbt: %s: invalid error message: %w", op, err)
	}
	return fmt.Errorf("tear-pbt: %s: %s", op, s)
}

type encoder struct {
	buf []byte
	err error
}

func (w *encoder) u8(v uint8)    { w.buf = append(w.buf, v) }
func (w *encoder) u32(v uint32)  { w.buf = binary.LittleEndian.AppendUint32(w.buf, v) }
func (w *encoder) u64(v uint64)  { w.buf = binary.LittleEndian.AppendUint64(w.buf, v) }
func (w *encoder) f64(v float64) { w.u64(math.Float64bits(v)) }

func (w *encoder) count(n int) {
	if n < 0 || n > math.MaxUint32 {
		w.err = fmt.Errorf("tear-pbt: count %d outside uint32 range", n)
		return
	}
	w.u32(uint32(n))
}

func (w *encoder) flag(v bool) {
	if v {
		w.u8(1)
	} else {
		w.u8(0)
	}
}

func (w *encoder) str(s string) {
	if len(s) > maxBytes-len(w.buf)-4 {
		w.err = errors.New("tear-pbt: string exceeds ABI limit")
		return
	}
	if !utf8.ValidString(s) {
		w.err = errors.New("tear-pbt: input string is not UTF-8")
		return
	}
	w.count(len(s))
	w.buf = append(w.buf, s...)
}

func (w *encoder) optStr(s *string) {
	w.flag(s != nil)
	if s != nil {
		w.str(*s)
	}
}

func (w *encoder) optU64(v *uint64) {
	w.flag(v != nil)
	if v != nil {
		w.u64(*v)
	}
}

func (w *encoder) origin(o Origin) {
	w.str(o.Property)
	w.str(o.OperatorPath)
	w.str(o.Verdict)
}

func (w *encoder) spans(spans []Span) {
	w.count(len(spans))
	for _, s := range spans {
		w.u8(s.Kind)
		w.u32(s.Start)
		w.u32(s.End)
	}
}

// Keep the first decoding error and stop consuming input. finish also catches
// an unexpected trailing field (e.g. a library with a different wire layout).
type decoder struct {
	buf []byte
	err error
}

func (d *decoder) fail(reason string) {
	if d.err == nil {
		d.err = errors.New("tear-pbt: malformed output: " + reason)
	}
}

func (d *decoder) finish() error {
	if len(d.buf) != 0 {
		d.fail("trailing bytes")
	}
	return d.err
}

func (d *decoder) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n > len(d.buf) {
		d.fail("message ends too soon")
		return nil
	}
	b := d.buf[:n]
	d.buf = d.buf[n:]
	return b
}

func (d *decoder) u8() uint8 {
	if b := d.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (d *decoder) u32() uint32 {
	if b := d.take(4); b != nil {
		return binary.LittleEndian.Uint32(b)
	}
	return 0
}

func (d *decoder) u64() uint64 {
	if b := d.take(8); b != nil {
		return binary.LittleEndian.Uint64(b)
	}
	return 0
}

func (d *decoder) f64() float64 { return math.Float64frombits(d.u64()) }
func (d *decoder) count() int   { return int(d.u32()) }

func (d *decoder) flag() bool {
	v := d.u8()
	if v > 1 {
		d.fail("invalid flag")
	}
	return v == 1
}

func (d *decoder) str() string {
	b := d.take(d.count())
	if !utf8.Valid(b) {
		d.fail("invalid UTF-8")
	}
	return string(b)
}

func optional[T any](d *decoder, read func() T) *T {
	if !d.flag() {
		return nil
	}
	v := read()
	return &v
}

func list[T any](d *decoder, read func() T) []T {
	n := d.count()
	// Every element occupies at least one byte. Don't preallocate from an
	// unverified count or continue a long loop after a truncated element.
	if n > len(d.buf) {
		d.fail("list exceeds message")
		return nil
	}
	items := make([]T, 0, min(n, 64))
	for range n {
		item := read()
		if d.err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (d *decoder) origin() Origin {
	return Origin{Property: d.str(), OperatorPath: d.str(), Verdict: d.str()}
}

// DecodedToken includes the core's canonical re-encoding of the input token.
type DecodedToken struct {
	Version   uint8
	Seed      uint64
	Identity  *TokenIdentity
	Words     []uint64
	Spans     []Span
	Reencoded string
}

// TokenIdentity is present for a token bound to a property.
type TokenIdentity struct {
	ID   [16]byte
	Name string
	File *string
}

func decodeTokenOutput(out output) (DecodedToken, error) {
	d := decoder{buf: out.msg}
	if len(out.words)%3 != 0 {
		d.fail("incomplete token atom")
	}
	t := DecodedToken{Version: d.u8(), Seed: d.u64(), Words: out.words}
	if d.flag() {
		id := &TokenIdentity{}
		if d.count() != len(id.ID) {
			d.fail("invalid identity length")
		}
		copy(id.ID[:], d.take(len(id.ID)))
		id.Name = d.str()
		id.File = optional(&d, d.str)
		t.Identity = id
	}
	t.Spans = list(&d, func() Span {
		s := Span{Kind: d.u8(), Start: d.u32(), End: d.u32()}
		if s.Kind > 4 {
			d.fail("invalid span kind")
		}
		return s
	})
	t.Reencoded = d.str()
	if err := d.finish(); err != nil {
		return DecodedToken{}, err
	}
	return t, nil
}
