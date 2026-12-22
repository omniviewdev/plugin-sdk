package visuals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// ScalarKind is the type of a selector value.
type ScalarKind uint8

// The selector value types.
const (
	ScalarString ScalarKind = iota + 1
	ScalarNumber
	ScalarBool
)

// Scalar is a selector value: a string, a finite number or a boolean. It is
// comparable, so compiled rules index by it.
type Scalar struct {
	kind ScalarKind
	text string
	num  float64
	// cut is how many more bytes the string encodes to than what text holds of
	// it, when it was too long to keep. Only the graph's style budget reads it.
	cut int
}

// StringScalar returns a string selector value.
func StringScalar(value string) Scalar { return Scalar{kind: ScalarString, text: value, num: 0} }

// NumberScalar returns a numeric selector value. -0 is 0.
func NumberScalar(value float64) Scalar {
	if value == 0 {
		value = 0
	}
	return Scalar{kind: ScalarNumber, text: "", num: value}
}

// BoolScalar returns a boolean selector value.
func BoolScalar(value bool) Scalar {
	var num float64
	if value {
		num = 1
	}
	return Scalar{kind: ScalarBool, text: "", num: num}
}

// Kind reports the value's type; zero for an unset value.
func (s Scalar) Kind() ScalarKind { return s.kind }

// Text is the value of a string; empty for the other kinds.
func (s Scalar) Text() string { return s.text }

// Number is the value of a number, 1 or 0 for a boolean, and 0 for a string.
func (s Scalar) Number() float64 { return s.num }

// MarshalJSON encodes the plain JSON value.
func (s Scalar) MarshalJSON() ([]byte, error) {
	switch s.kind {
	case ScalarString:
		return json.Marshal(s.text)
	case ScalarNumber:
		return json.Marshal(s.num)
	case ScalarBool:
		return json.Marshal(s.num != 0)
	}
	return nil, errors.New("unset selector value")
}

// UnmarshalJSON decodes a plain JSON string, number or boolean. It refuses a
// text over [MaxRuleBytes] without reading it. Of a string longer than any a
// rule admits it keeps only the start, past 512 bytes, which [ValidateRule]
// still refuses.
func (s *Scalar) UnmarshalJSON(data []byte) error {
	if len(data) > MaxRuleBytes {
		return fmt.Errorf("a selector value is larger than %d MiB", MaxRuleBytes/mib)
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return errors.New("missing selector value")
	}
	switch data[0] {
	case '"':
		cut := 0
		if len(data) > maxDecodedString && json.Valid(data) {
			if short := shortenStrings(data); len(short) < len(data) {
				cut = encodedSize(data) - encodedSize(short)
				data = short
			}
		}
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		*s = StringScalar(text)
		s.cut = cut
	case 't', 'f':
		var value bool
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*s = BoolScalar(value)
	case 'n', '[', '{':
		return errors.New("a selector value is a string, a number or a boolean")
	default:
		var value float64
		if err := json.Unmarshal(data, &value); err != nil {
			return err
		}
		*s = NumberScalar(value)
	}
	return nil
}
