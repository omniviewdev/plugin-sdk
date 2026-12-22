package visuals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Byte units of the bounds and their messages.
const (
	kib = 1 << 10
	mib = 1 << 20
)

// MaxRuleBytes bounds the text of one rule. It is the bound of a whole pack
// file, so no rule of a pack that a host loads is larger.
const MaxRuleBytes = maxPackBytes

// strictDecode decodes one JSON value, rejecting unknown fields and trailing
// data. It bounds nothing: the caller bounds data first.
func strictDecode(data []byte, into any) error {
	if len(data) == 0 {
		return errors.New("missing value")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

// DecodeRule decodes one rule. It checks no rule of the language: see
// [ValidateRule]. A rule that is not well formed is returned as far as it
// decoded, so a caller can name it by its id.
//
// It refuses a text over [MaxRuleBytes] without reading it. It keeps of a
// longer string than any the language admits only its start, past 512 bytes,
// and of a longer list only 33 entries, which is enough for [ValidateRule] to
// refuse either. What it leaves out of a list is still decoded, a few entries
// at a time, so the bounds never change which rules are accepted.
func DecodeRule(raw json.RawMessage) (Rule, error) {
	var rule Rule
	if len(raw) > MaxRuleBytes {
		return rule, fmt.Errorf("the rule is larger than %d MiB", MaxRuleBytes/mib)
	}
	text, leftOut := []byte(raw), error(nil)
	if overBounds(raw) {
		var whole json.RawMessage
		if err := strictDecode(raw, &whole); err != nil {
			return rule, notWellFormed(err)
		}
		text, leftOut = boundLists(shortenStrings(whole), ruleLists(), decodesAs[Rule])
	}
	err := strictDecode(text, &rule)
	if err == nil {
		err = leftOut
	}
	if err != nil {
		var probe Rule
		_ = json.Unmarshal(text, &probe)
		return probe, notWellFormed(err)
	}
	return rule, nil
}

func notWellFormed(err error) error {
	return fmt.Errorf("the rule is not well formed: %s", jsonProblem(err))
}

// jsonProblem words a decoding error without echoing document content, but for
// the name of an unknown field.
func jsonProblem(err error) string {
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return "invalid JSON"
	case errors.As(err, &kind):
		if kind.Field != "" {
			return kind.Field + " has the wrong type"
		}
		return "a value has the wrong type"
	}
	if quoted, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		name, _ := strconv.Unquote(quoted) // the decoder quoted it with %q
		return "unknown field " + strconv.Quote(echo(name))
	}
	return err.Error()
}
