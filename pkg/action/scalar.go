package action

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	scalarNull      = "null"
	scalarBool      = "bool"
	scalarString    = "string"
	scalarInt       = "int64"
	scalarUint      = "uint64"
	scalarDouble    = "double"
	scalarTimestamp = "timestamp"

	maxScalarBytes = 16 << 20
)

// Scalar is a tagged value without containers. Kind selects a single payload:
// null has none; bool, string, int64, uint64, double and timestamp use their
// corresponding fields. Int and Uint are canonical decimal strings, and Double
// is finite and preserves negative zero. Timestamps serialize as UTC RFC3339Nano.
type Scalar struct {
	Kind      string  `json:"kind"`
	Bool      bool    `json:"-"`
	String    string  `json:"-"`
	Int       string  `json:"-"`
	Uint      string  `json:"-"`
	Double    float64 `json:"-"`
	Timestamp string  `json:"-"`
}

type scalarEncoding struct {
	size      actionFootprint
	timestamp string
}

func inspectScalar(v *Scalar) (scalarEncoding, error) {
	if v.Kind != scalarBool && v.Bool ||
		v.Kind != scalarString && v.String != "" ||
		v.Kind != scalarInt && v.Int != "" ||
		v.Kind != scalarUint && v.Uint != "" ||
		v.Kind != scalarDouble && (v.Double != 0 || math.Signbit(v.Double)) ||
		v.Kind != scalarTimestamp && v.Timestamp != "" {
		return scalarEncoding{}, errors.New("inactive action scalar payload")
	}
	var value actionFootprint
	var timestamp string
	switch v.Kind {
	case scalarNull:
		// Null has no member named value.
	case scalarBool:
		value = actionBool(v.Bool)
	case scalarString:
		if len(v.String) > maxScalarBytes {
			return scalarEncoding{}, limitError("action scalar byte limit")
		}
		if !utf8.ValidString(v.String) {
			return scalarEncoding{}, errors.New("invalid UTF-8 action scalar")
		}
		value = actionText(v.String)
	case scalarInt, scalarUint:
		text := v.Int
		if v.Kind == scalarUint {
			text = v.Uint
		}
		if !canonicalScalarInt(text, v.Kind == scalarUint) {
			return scalarEncoding{}, errors.New("action scalar requires a canonical 64-bit integer")
		}
		value = actionText(text)
	case scalarDouble:
		if math.IsNaN(v.Double) || math.IsInf(v.Double, 0) {
			return scalarEncoding{}, errors.New("nonfinite action scalar double")
		}
		var buf [32]byte
		value = actionAtom(len(strconv.AppendFloat(buf[:0], v.Double, 'g', -1, 64)))
	case scalarTimestamp:
		var err error
		timestamp, err = canonicalScalarTimestamp(v.Timestamp)
		if err != nil {
			return scalarEncoding{}, err
		}
		value = actionText(timestamp)
	default:
		return scalarEncoding{}, errors.New("unknown action scalar kind")
	}
	size := actionContainer()
	size.member("kind", actionText(v.Kind))
	if v.Kind != scalarNull {
		size.member("value", value)
	}
	if size.bytes > maxScalarBytes {
		return scalarEncoding{}, limitError("action scalar byte limit")
	}
	return scalarEncoding{size: size, timestamp: timestamp}, nil
}

func canonicalScalarInt(s string, unsigned bool) bool {
	if len(s) == 0 || len(s) > 20 || s[0] == '+' || len(s) > 1 && s[0] == '0' || strings.HasPrefix(s, "-0") {
		return false
	}
	if unsigned {
		_, err := strconv.ParseUint(s, 10, 64)
		return err == nil
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

func canonicalScalarTimestamp(s string) (string, error) {
	invalid := errors.New("invalid action scalar timestamp")
	if len(s) < 20 || len(s) > 35 || s[13] != ':' || s[16] != ':' {
		return "", invalid
	}
	zone := s[19:]
	if zone[0] == '.' {
		i := 1
		for i < len(zone) && zone[i] >= '0' && zone[i] <= '9' {
			i++
		}
		if i == 1 || i > 10 {
			return "", invalid
		}
		zone = zone[i:]
	}
	if zone != "Z" && (len(zone) != 6 || zone[0] != '+' && zone[0] != '-' || zone[3] != ':' ||
		zone[1:3] > "23" || zone[4:6] > "59") {
		return "", invalid
	}
	timestamp, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || timestamp.Year() < 1 {
		return "", invalid
	}
	utc := timestamp.UTC()
	if utc.Year() < 1 || utc.Year() > 9999 {
		return "", invalid
	}
	return utc.Format(time.RFC3339Nano), nil
}

// MarshalJSON emits the same tagged encoding as a resource scalar.
func (v Scalar) MarshalJSON() ([]byte, error) {
	wire, err := inspectScalar(&v)
	if err != nil {
		return nil, err
	}
	var text string
	switch v.Kind {
	case scalarNull:
		return []byte(`{"kind":"null"}`), nil
	case scalarBool:
		if v.Bool {
			return []byte(`{"kind":"bool","value":true}`), nil
		}
		return []byte(`{"kind":"bool","value":false}`), nil
	case scalarString:
		text = v.String
	case scalarInt:
		text = v.Int
	case scalarUint:
		text = v.Uint
	case scalarDouble:
		out := make([]byte, 0, wire.size.bytes)
		out = append(out, `{"kind":"double","value":`...)
		out = strconv.AppendFloat(out, v.Double, 'g', -1, 64)
		return append(out, '}'), nil
	case scalarTimestamp:
		text = wire.timestamp
	}
	return json.Marshal(struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	}{v.Kind, text})
}

// UnmarshalJSON admits a lossless scalar and leaves the receiver unchanged on failure.
func (v *Scalar) UnmarshalJSON(data []byte) error {
	fields, err := strictJSONObject(data, jsonLimits{bytes: maxScalarBytes, depth: toolJSONDepth, nodes: maxDescriptorNodes})
	if err != nil {
		return err
	}
	var out Scalar
	if raw, ok := fields["kind"]; !ok || json.Unmarshal(raw, &out.Kind) != nil || out.Kind == "" {
		return errors.New("action scalar kind must be a string")
	}
	if out.Kind == scalarNull {
		if len(fields) != 1 {
			return errors.New("null action scalar cannot have a payload")
		}
		*v = out
		return nil
	}
	raw, hasValue := fields["value"]
	if !hasValue || len(fields) != 2 || nullActionJSON(raw) {
		return errors.New("action scalar requires only kind and a non-null value")
	}
	var target any
	switch out.Kind {
	case scalarBool:
		target = &out.Bool
	case scalarString:
		target = &out.String
	case scalarInt:
		target = &out.Int
	case scalarUint:
		target = &out.Uint
	case scalarDouble:
		target = &out.Double
	case scalarTimestamp:
		target = &out.Timestamp
	default:
		return errors.New("unknown action scalar kind")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return errors.New("invalid action scalar payload type")
	}
	wire, err := inspectScalar(&out)
	if err != nil {
		return err
	}
	out.Timestamp = wire.timestamp
	*v = out
	return nil
}
