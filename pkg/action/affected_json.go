package action

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
)

// MarshalJSON validates f and encodes empty resource and scope slices as arrays.
func (f AffectedFrame) MarshalJSON() ([]byte, error) {
	size, err := f.jsonSize()
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, size)
	out = strconv.AppendUint(append(out, `{"sequence":`...), uint64(f.Sequence), 10)
	out = append(out, `,"resources":[`...)
	for i := range f.Resources {
		if i != 0 {
			out = append(out, ',')
		}
		out = appendAffectedResource(out, &f.Resources[i])
	}
	out = strconv.AppendBool(append(out, `],"final":`...), f.Final)
	return append(out, '}'), nil
}

func appendAffectedResource(out []byte, r *AffectedResource) []byte {
	out = appendQuotedJSON(append(out, `{"type":`...), r.Type)
	out = append(out, `,"scope":[`...)
	for i, entry := range r.Scope {
		if i != 0 {
			out = append(out, ',')
		}
		out = appendQuotedJSON(append(out, `{"dimension":`...), entry.Dimension)
		out = appendQuotedJSON(append(out, `,"value":`...), entry.Value)
		out = append(out, '}')
	}
	out = appendQuotedJSON(append(out, `],"id":`...), r.ID)
	out = appendQuotedJSON(append(out, `,"incarnation":`...), r.Incarnation)
	out = appendQuotedJSON(append(out, `,"disposition":`...), r.Disposition)
	return append(out, '}')
}

// UnmarshalJSON accepts only exact, non-null receipt fields. It rejects
// malformed or oversized frames without changing f.
func (f *AffectedFrame) UnmarshalJSON(data []byte) error {
	if len(data) > MaxAffectedFrameBytes {
		return limitError("affected frame exceeds byte budget")
	}
	if err := checkJSONUnicode(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	r := affectedJSONReader{decoder: decoder, remaining: MaxAffectedFrameBytes}
	var out AffectedFrame
	if err := r.object(
		affectedField("sequence", &out.Sequence, r.sequence),
		affectedField("resources", &out.Resources, r.resources),
		affectedField("final", &out.Final, r.final),
	); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing affected JSON data")
	}
	if err := out.validateShape(); err != nil {
		return err
	}
	if err := validateAffectedIdentities(out.Resources); err != nil {
		return err
	}
	*f = out
	return nil
}

// Read only the typed vocabulary, not a generic tree. Charge compact JSON bytes
// as tokens arrive, before growing either the receipts list or a scope list.
type affectedJSONReader struct {
	decoder   *json.Decoder
	remaining int
}

func (r *affectedJSONReader) spend(n int) error {
	r.remaining -= n
	if r.remaining < 0 {
		return limitError("affected frame exceeds byte budget")
	}
	return nil
}

func affectedToken[T any](r *affectedJSONReader) (T, error) {
	token, err := r.decoder.Token()
	value, ok := token.(T)
	if err != nil || !ok {
		return value, errors.New("invalid affected JSON value")
	}
	return value, nil
}

func (r *affectedJSONReader) delim(want json.Delim) error {
	if got, err := affectedToken[json.Delim](r); err != nil || got != want {
		return errors.New("unexpected affected JSON delimiter")
	}
	return nil
}

type affectedJSONField struct {
	name string
	read func() error
}

func affectedField[T any](name string, dst *T, read func() (T, error)) affectedJSONField {
	return affectedJSONField{name: name, read: func() error {
		value, err := read()
		*dst = value
		return err
	}}
}

func (r *affectedJSONReader) object(fields ...affectedJSONField) error {
	if err := r.delim('{'); err != nil {
		return err
	}
	if err := r.spend(2); err != nil { // Braces.
		return err
	}
	var seen uint8
	for r.decoder.More() {
		name, err := affectedToken[string](r)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(fields, func(field affectedJSONField) bool { return field.name == name })
		if i < 0 {
			return errors.New("unknown affected JSON field")
		}
		bit := uint8(1 << i)
		if seen&bit != 0 {
			return errors.New("duplicate affected JSON field")
		}
		punctuation := len(name) + 3 // Key, quotes, and colon.
		if seen != 0 {
			punctuation++
		}
		if err := r.spend(punctuation); err != nil {
			return err
		}
		if err := fields[i].read(); err != nil {
			return err
		}
		seen |= bit
	}
	if err := r.delim('}'); err != nil {
		return err
	}
	if seen != (1<<len(fields))-1 {
		return errors.New("missing required affected JSON field")
	}
	return nil
}

func affectedArray[T any](r *affectedJSONReader, resourceLimit int, read func() (T, error)) ([]T, error) {
	if err := r.delim('['); err != nil {
		return nil, err
	}
	if err := r.spend(2); err != nil { // Brackets.
		return nil, err
	}
	items := []T{}
	for r.decoder.More() {
		if resourceLimit != 0 && len(items) == resourceLimit {
			return nil, limitError("affected frame exceeds resource count")
		}
		if len(items) != 0 {
			if err := r.spend(1); err != nil { // Comma.
				return nil, err
			}
		}
		item, err := read()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, r.delim(']')
}

func (r *affectedJSONReader) sequence() (uint32, error) {
	value, err := affectedToken[json.Number](r)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(string(value), 10, 32)
	if err != nil || n == 0 {
		return 0, errors.New("affected frame sequence must be a positive uint32")
	}
	return uint32(n), r.spend(len(value))
}

func (r *affectedJSONReader) final() (bool, error) {
	value, err := affectedToken[bool](r)
	if err != nil {
		return false, err
	}
	return value, r.spend(actionBool(value).bytes)
}

func (r *affectedJSONReader) text() (string, error) {
	value, err := affectedToken[string](r)
	if err != nil {
		return "", err
	}
	return value, r.spend(quotedJSONSize(value))
}

func (r *affectedJSONReader) resources() ([]AffectedResource, error) {
	return affectedArray(r, MaxAffectedResources, r.resource)
}

func (r *affectedJSONReader) resource() (AffectedResource, error) {
	var out AffectedResource
	if err := r.object(
		affectedField("type", &out.Type, r.text),
		affectedField("scope", &out.Scope, r.scope),
		affectedField("id", &out.ID, r.text),
		affectedField("incarnation", &out.Incarnation, r.text),
		affectedField("disposition", &out.Disposition, r.text),
	); err != nil {
		return AffectedResource{}, err
	}
	return out, out.validateFields()
}

func (r *affectedJSONReader) scope() ([]AffectedScope, error) {
	previous := ""
	return affectedArray(r, 0, func() (AffectedScope, error) {
		var entry AffectedScope
		if err := r.object(
			affectedField("dimension", &entry.Dimension, r.text),
			affectedField("value", &entry.Value, r.text),
		); err != nil {
			return AffectedScope{}, err
		}
		if err := validateAffectedDimension(entry.Dimension, previous); err != nil {
			return AffectedScope{}, err
		}
		previous = entry.Dimension
		return entry, nil
	})
}
