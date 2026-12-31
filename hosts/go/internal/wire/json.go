package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"unicode/utf8"
)

// Marshal encodes an app value for a v4 frame. Unlike a number received on
// the wire, a Go float's negative zero is sent as zero, even inside a container.
func Marshal(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	if err := appendJSON(&buf, v); err != nil {
		return nil, fmt.Errorf("marshal host value: %w", err)
	}
	return checkJSON(buf.Bytes(), true)
}

func appendJSON(buf *bytes.Buffer, v any) error {
	start := buf.Len()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	buf.Truncate(buf.Len() - 1) // Encoder adds a newline.
	// encoding/json repairs invalid Go strings with U+FFFD, escaped on Go
	// 1.23 and literal on newer toolchains. Both forms are also valid input,
	// so inspect the original strings only on this slow path.
	data := buf.Bytes()[start:]
	if (bytes.Contains(data, []byte(`\ufffd`)) || bytes.ContainsRune(data, utf8.RuneError)) &&
		invalidString(reflect.ValueOf(v), make(map[reference]bool)) {
		return fmt.Errorf("invalid UTF-8 in host value")
	}
	return nil
}

// Custom marshalers and fields skipped by encoding/json can hide cycles.
// Track references rather than limiting Go pointer depth like JSON nesting.
type reference struct {
	typ    reflect.Type
	ptr    uintptr
	length int
}

func invalidString(v reflect.Value, seen map[reference]bool) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		ref := reference{typ: v.Type(), ptr: v.Pointer()}
		if v.Kind() == reflect.Slice {
			ref.length = v.Len()
		}
		if seen[ref] {
			return false
		}
		seen[ref] = true
	}
	switch v.Kind() {
	case reflect.String:
		return !utf8.ValidString(v.String())
	case reflect.Interface, reflect.Pointer:
		return invalidString(v.Elem(), seen)
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() != reflect.Uint8 {
			for i := 0; i < v.Len(); i++ {
				if invalidString(v.Index(i), seen) {
					return true
				}
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if invalidString(it.Key(), seen) || invalidString(it.Value(), seen) {
				return true
			}
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			field := v.Type().Field(i)
			if field.IsExported() && field.Tag.Get("json") != "-" && invalidString(v.Field(i), seen) {
				return true
			}
		}
	}
	return false
}

// checkJSON checks the parts of protocol JSON that encoding/json accepts or
// silently changes. Scan the original bytes rather than decoding to any: a
// round trip through float64 would change large integers, and a map would lose
// duplicate keys. Only Marshal may replace negative zero in its own buffer.
func checkJSON(data []byte, normalizeZero bool) ([]byte, error) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, fmt.Errorf("invalid UTF-8 JSON")
	}
	var keys [64]map[string]bool
	depth, copied := 0, 0
	var normalized []byte
	for i := 0; i < len(data); {
		switch c := data[i]; {
		case c == '{' || c == '[':
			if depth == len(keys) {
				return nil, fmt.Errorf("host JSON nesting exceeds 64 levels")
			}
			depth++
			i++
		case c == '}' || c == ']':
			depth--
			keys[depth] = nil
			i++
		case c == '"':
			start := i
			end, err := stringEnd(data, start)
			if err != nil {
				return nil, err
			}
			i = end
			if rest := bytes.TrimLeft(data[end:], " \t\r\n"); len(rest) == 0 || rest[0] != ':' {
				continue
			}
			// Compare decoded keys, so "a" and "\u0061" collide.
			var key string
			if bytes.IndexByte(data[start:end], '\\') < 0 {
				key = string(data[start+1 : end-1])
			} else if err := json.Unmarshal(data[start:end], &key); err != nil {
				return nil, err
			}
			if key == "__proto__" {
				return nil, fmt.Errorf("forbidden JSON object key __proto__")
			}
			seen := keys[depth-1]
			if seen == nil {
				seen = make(map[string]bool)
				keys[depth-1] = seen
			}
			if seen[key] {
				return nil, fmt.Errorf("duplicate JSON object key %q", key)
			}
			seen[key] = true
		case c == '-' || c >= '0' && c <= '9':
			start := i
			for i < len(data) && !isNumberEnd(data[i]) {
				i++
			}
			// Parse only for range and signed-zero checks, never for output.
			n, err := strconv.ParseFloat(string(data[start:i]), 64)
			if err != nil {
				return nil, fmt.Errorf("non-finite JSON number at byte %d", start)
			}
			if c == '-' && n == 0 {
				if !normalizeZero {
					return nil, fmt.Errorf("negative zero in host JSON at byte %d", start)
				}
				normalized = append(normalized, data[copied:start]...)
				normalized = append(normalized, '0')
				copied = i
			}
		default:
			i++
		}
	}
	if copied != 0 {
		return append(normalized, data[copied:]...), nil
	}
	return data, nil
}

func isNumberEnd(c byte) bool {
	return c == ',' || c == '}' || c == ']' || c <= ' '
}

// json.Valid already checked syntax, including the four hex digits of each
// escape. It permits unpaired UTF-16 surrogates, which Unmarshal turns into
// U+FFFD, potentially changing an action or making two task names identical.
func stringEnd(data []byte, start int) (int, error) {
	for i := start + 1; ; i++ {
		switch data[i] {
		case '"':
			return i + 1, nil
		case '\\':
			i++
			if data[i] != 'u' {
				continue
			}
			code, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
			i += 4
			if code < 0xd800 || code > 0xdfff {
				continue
			}
			if code <= 0xdbff && i+6 < len(data) && string(data[i+1:i+3]) == `\u` {
				low, _ := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
				if low >= 0xdc00 && low <= 0xdfff {
					i += 6
					continue
				}
			}
			return 0, fmt.Errorf("unpaired JSON surrogate at byte %d", i-5)
		}
	}
}
