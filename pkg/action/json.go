package action

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"
)

// ErrLimit identifies a declaration or instance that exceeds an action budget.
var ErrLimit = errors.New("action budget exceeded")

func limitError(reason string) error { return fmt.Errorf("%s: %w", reason, ErrLimit) }

type jsonLimits struct{ bytes, depth, nodes int }

const toolJSONDepth = 128

var toolJSONLimits = jsonLimits{bytes: 1 << 20, depth: toolJSONDepth, nodes: 10000}

// ValidateJSON checks one JSON value for malformed encoding, duplicate members,
// and the tools byte, structural, and exact-number budgets.
func ValidateJSON(data []byte) error {
	_, _, err := readJSON(data, toolJSONLimits, false)
	return err
}

func strictJSONObject(data []byte, limits jsonLimits) (map[string]json.RawMessage, error) {
	if _, _, err := readJSON(data, limits, false); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, errors.New("expected JSON object")
	}
	return fields, nil
}

func readJSON(data []byte, limits jsonLimits, keep bool) (any, int, error) {
	if len(data) > limits.bytes {
		return nil, 0, limitError("JSON exceeds byte budget")
	}
	if err := checkJSONUnicode(data); err != nil {
		return nil, 0, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	r := jsonReader{decoder: decoder, limits: limits, keep: keep}
	value, err := r.value(1)
	if err != nil {
		return nil, 0, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, 0, errors.New("trailing JSON data")
	}
	return value, r.nodes, nil
}

type jsonReader struct {
	decoder *json.Decoder
	limits  jsonLimits
	nodes   int
	keep    bool
}

func (r *jsonReader) value(depth int) (any, error) {
	r.nodes++
	if depth > r.limits.depth {
		return nil, limitError("JSON depth exceeds structural budget")
	}
	if r.nodes > r.limits.nodes {
		return nil, limitError("JSON node count exceeds structural budget")
	}
	token, err := r.decoder.Token()
	if err != nil {
		return nil, errors.New("invalid JSON value")
	}
	switch token := token.(type) {
	case json.Delim:
		switch token {
		case '{':
			return r.object(depth)
		case '[':
			return r.array(depth)
		default:
			return nil, errors.New("unexpected JSON delimiter")
		}
	case json.Number:
		if err := checkNumberBudget(string(token)); err != nil {
			return nil, err
		}
	}
	if !r.keep {
		return nil, nil
	}
	return token, nil
}

func (r *jsonReader) object(depth int) (any, error) {
	var object map[string]any
	var names map[string]struct{}
	for r.decoder.More() {
		key, err := r.decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, errors.New("invalid JSON member name")
		}
		_, exists := object[name]
		if !r.keep {
			_, exists = names[name]
		}
		if exists {
			return nil, errors.New("duplicate JSON member")
		}
		value, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		if r.keep {
			if object == nil {
				object = make(map[string]any)
			}
			object[name] = value
		} else {
			if names == nil {
				names = make(map[string]struct{})
			}
			names[name] = struct{}{}
		}
	}
	end, err := r.decoder.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errors.New("invalid JSON object")
	}
	return object, nil
}

func (r *jsonReader) array(depth int) (any, error) {
	var list []any
	for r.decoder.More() {
		value, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		if r.keep {
			list = append(list, value)
		}
	}
	end, err := r.decoder.Token()
	if err != nil || end != json.Delim(']') {
		return nil, errors.New("invalid JSON array")
	}
	return list, nil
}

// encoding/json replaces malformed UTF-8 and unpaired surrogate escapes.
// Reject them instead, including in member names, before comparing strings.
func checkJSONUnicode(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("invalid JSON UTF-8")
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		for i++; i < len(data) && data[i] != '"'; i++ {
			if data[i] != '\\' {
				continue
			}
			i++
			if i == len(data) || data[i] != 'u' {
				continue
			}
			unit, ok := jsonCodeUnit(data[i+1:])
			if !ok {
				return errors.New("invalid JSON Unicode escape")
			}
			i += 4
			switch {
			case unit >= 0xd800 && unit <= 0xdbff:
				if i+2 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
					return errors.New("unpaired JSON surrogate")
				}
				low, ok := jsonCodeUnit(data[i+3:])
				if !ok || low < 0xdc00 || low > 0xdfff {
					return errors.New("unpaired JSON surrogate")
				}
				i += 6
			case unit >= 0xdc00 && unit <= 0xdfff:
				return errors.New("unpaired JSON surrogate")
			}
		}
	}
	return nil
}

func jsonCodeUnit(data []byte) (uint64, bool) {
	if len(data) < 4 {
		return 0, false
	}
	n, err := strconv.ParseUint(string(data[:4]), 16, 16)
	return n, err == nil
}

// quotedJSONSize returns the compact encoding/json size of a valid UTF-8 string.
func quotedJSONSize(text string) int {
	size := len(text) + 2
	for i := 0; i < len(text); {
		escape, width := jsonQuoteEscape(text, i)
		switch escape {
		case 0:
		case 'u':
			size += 6 - width
		default:
			size++
		}
		i += width
	}
	return size
}

func appendQuotedJSON(dst []byte, text string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(text); {
		escape, width := jsonQuoteEscape(text, i)
		if escape != 0 {
			dst = append(dst, text[start:i]...)
			dst = append(dst, '\\', escape)
			if escape == 'u' {
				if width == 1 {
					c := text[i]
					dst = append(dst, '0', '0', hex[c>>4], hex[c&0xf])
				} else {
					dst = append(dst, '2', '0', '2', hex[text[i+2]&0xf])
				}
			}
			start = i + width
		}
		i += width
	}
	return append(append(dst, text[start:]...), '"')
}

// jsonQuoteEscape reports the escape and how many source bytes it replaces.
func jsonQuoteEscape(text string, i int) (byte, int) {
	c := text[i]
	switch c {
	case '"', '\\':
		return c, 1
	case '\b':
		return 'b', 1
	case '\f':
		return 'f', 1
	case '\n':
		return 'n', 1
	case '\r':
		return 'r', 1
	case '\t':
		return 't', 1
	case '<', '>', '&':
		return 'u', 1
	}
	if c < 0x20 {
		return 'u', 1
	}
	if c == 0xe2 && i+2 < len(text) && text[i+1] == 0x80 && (text[i+2] == 0xa8 || text[i+2] == 0xa9) {
		return 'u', 3
	}
	return 0, 1
}
