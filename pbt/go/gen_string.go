package pbt

import "sort"

// Charset selects a prefix of the Unicode simplicity table (§4.5).
type Charset string

const (
	Alphanumeric   Charset = "alphanumeric"
	ASCIIPrintable Charset = "ascii_printable"
	ASCII          Charset = "ascii"
	Unicode        Charset = "unicode"
)

// String draws valid UTF-8. Length bounds count Unicode scalar values, not
// bytes or grapheme clusters. The default charset is Unicode.
func String(min, max int, charset ...Charset) Gen[string] {
	return Map(Slice(Rune(charset...), min, max), func(chars []rune) string { return string(chars) })
}

// Rune draws one Unicode scalar, shrinking toward 'a'.
func Rune(charset ...Charset) Gen[rune] {
	width := optionalArg(charset, Unicode).size()
	var edges []uint64
	// Rank offsets of char_table.json's edge_codepoints, in declaration order.
	for _, rank := range [...]uint64{98, 95, 62, 64, 67, 69, 86, 127, 201, 257, 368, 377, 383, 384, 378, 389, 391, 392, 463, 481} {
		if rank < width {
			edges = append(edges, rank)
		}
	}
	return NewGen(func(s *Source) rune {
		return runeAtRank(s.biasedAtom(width, 0, edges))
	})
}

func (c Charset) size() uint64 {
	switch c {
	case Alphanumeric:
		return 62
	case ASCIIPrintable:
		return 95
	case ASCII:
		return 128
	case Unicode:
		return 0x110000 - 0x800
	default:
		panic("pbt: unsupported string charset: " + string(c))
	}
}

// Each pair starts a consecutive run of scalars in pbt/spec/data/char_table.json.
// The tail covers the remaining code points in order, omitting surrogates.
func runeAtRank(rank uint64) rune {
	segments := [...]struct {
		offset uint64
		first  rune
	}{
		{0, 'a'}, {26, 'A'}, {52, '0'}, {62, ' '}, {63, '!'}, {78, ':'}, {85, '['}, {91, '{'},
		{95, '\n'}, {96, '\r'}, {97, '\t'}, {98, 0}, {99, 1}, {107, 11}, {109, 14}, {127, 127},
		{128, 0x00a0}, {224, 0x0080}, {256, 0x0300}, {368, 0x200b}, {373, 0x202a},
		{378, 0xfeff}, {379, 0xd7fb}, {384, 0xe000}, {389, 0xfffd}, {392, 0x10000},
		{397, 0x1f600}, {477, 0x10fffb}, {482, 0x0100}, {994, 0x0370}, {8317, 0x2010},
		{8343, 0x202f}, {55395, 0xe005}, {63325, 0xff00}, {63578, 0x10005}, {126549, 0x1f650},
	}
	i := sort.Search(len(segments), func(i int) bool { return segments[i].offset > rank })
	segment := segments[i-1]
	return segment.first + rune(rank-segment.offset)
}
