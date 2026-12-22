package visuals_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

func rawRule(when string) json.RawMessage {
	return json.RawMessage(`{"id":"a","target":{"provider":"fixture","type":"pods"},"style":{"tone":"red"},"when":` +
		when + `}`)
}

func repeated(n int, item string) string {
	return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
}

// No list is decoded past one entry more than the longest the language admits, 33, and validation still refuses it.
func TestAnOverLongListIsNotDecodedWhole(t *testing.T) {
	rule, err := visuals.DecodeRule(rawRule(repeated(10_000, `{"field":"name","op":"present"}`)))
	require.NoError(t, err)
	require.Len(t, rule.When, 33)
	require.EqualError(t, visuals.ValidateRule(rule, visuals.RuleContext{}), "a rule has at most 8 conditions")

	rule, err = visuals.DecodeRule(rawRule(`[{"field":"name","op":"in","values":` + repeated(10_000, "1") + `}]`))
	require.NoError(t, err)
	require.Len(t, rule.When, 1)
	require.Len(t, rule.When[0].Values, 33)
	require.EqualError(t, visuals.ValidateRule(rule, visuals.RuleContext{}), "condition 1: in takes 1 to 32 values")

	// A rule that does not decode is read again for its id, within the same bounds.
	rule, err = visuals.DecodeRule(rawRule(repeated(10_000, `{"field":1}`)))
	require.Error(t, err)
	require.Equal(t, "a", rule.ID)
	require.LessOrEqual(t, len(rule.When), 33)
}

func TestCuttingAListKeepsTheTextOfItsStrings(t *testing.T) {
	const awkward = `"],[{\"},\\"`
	values := repeated(32, awkward)
	rule, err := visuals.DecodeRule(rawRule(repeated(8, `{"field":"name","op":"in","values":`+values+`}`)))
	require.NoError(t, err)
	require.NoError(t, visuals.ValidateRule(rule, visuals.RuleContext{}))
	require.Len(t, rule.When, 8)
	require.Equal(t, visuals.StringScalar(`],[{"},\`), rule.When[7].Values[31])

	rule, err = visuals.DecodeRule(rawRule(`[{"field":"name","op":"in","values":` + repeated(40, awkward) +
		`},{"field":"last","op":"present"}]`))
	require.NoError(t, err)
	require.Len(t, rule.When[0].Values, 33)
	require.Equal(t, "last", rule.When[1].Field)
}

func TestAnOverLongListDoesNotHideAMalformedRule(t *testing.T) {
	long := string(rawRule(repeated(100, "{}")))
	cases := []struct{ raw, message string }{
		{long + " {}", "the rule is not well formed: trailing data"},
		{strings.Replace(long, "{}]", "{}@]", 1), "the rule is not well formed: invalid JSON"},
		{long[:len(long)-3], "the rule is not well formed: unexpected EOF"},
	}
	for _, c := range cases {
		_, err := visuals.DecodeRule(json.RawMessage(c.raw))
		require.EqualError(t, err, c.message)
	}
}

func TestARuleLargerThanAPackIsNotDecoded(t *testing.T) {
	padded := string(rawRule("[]")) + strings.Repeat(" ", visuals.MaxRuleBytes)
	rule, err := visuals.DecodeRule(json.RawMessage(padded))
	require.EqualError(t, err, "the rule is larger than 4 MiB")
	require.Empty(t, rule.ID)
	_, err = visuals.DecodeRule(json.RawMessage(padded[:visuals.MaxRuleBytes]))
	require.NoError(t, err)
}

// A string longer than every bound of the language is kept only far enough to stay over its bound.
func TestAnOverLongStringIsNotDecodedWhole(t *testing.T) {
	long := `"` + strings.Repeat("a", 100_000) + `"`
	rule, err := visuals.DecodeRule(rawRule(`[{"field":` + long + `,"key":` + long + `,"op":"eq","value":` + long + `}]`))
	require.NoError(t, err)
	require.LessOrEqual(t, len(rule.When[0].Field), 520)
	require.LessOrEqual(t, len(rule.When[0].Key), 520)
	require.LessOrEqual(t, len(rule.When[0].Value.Text()), 520)
	require.EqualError(t, visuals.ValidateRule(rule, visuals.RuleContext{}), "condition 1: the field is not a fact name")

	var value visuals.Scalar
	require.NoError(t, json.Unmarshal([]byte(long), &value))
	require.LessOrEqual(t, len(value.Text()), 520)
	selector := visuals.Selector{Field: "name", Op: visuals.OpEq, Value: &value}
	require.EqualError(t, visuals.ValidateRule(podRule("a", selector), visuals.RuleContext{}),
		"condition 1: a text value is longer than 256 bytes or is not UTF-8")
}

// A selector value decoded on its own has the bound of a rule, and the refusal does not repeat it.
func TestAScalarLargerThanARuleIsNotDecoded(t *testing.T) {
	overflowing := "1" + strings.Repeat("0", visuals.MaxRuleBytes)
	padded := "true" + strings.Repeat(" ", visuals.MaxRuleBytes)
	for _, data := range []string{overflowing, `"` + overflowing + `"`, padded} {
		var value visuals.Scalar
		require.EqualError(t, value.UnmarshalJSON([]byte(data)), "a selector value is larger than 4 MiB")
		require.Zero(t, value)
	}
	var value visuals.Scalar
	require.NoError(t, value.UnmarshalJSON([]byte("1"+strings.Repeat(" ", visuals.MaxRuleBytes-1))))
	require.Equal(t, visuals.NumberScalar(1), value)
}

func TestAMessageCutsTheTextItRepeats(t *testing.T) {
	name := strings.Repeat("u", 100_000)
	_, err := visuals.DecodeRule(json.RawMessage(`{"` + name + `":1}`))
	require.EqualError(t, err, `the rule is not well formed: unknown field "`+name[:256]+`…"`)

	rule := podRule("a")
	rule.Style = visuals.Style{Asset: "a" + strings.Repeat("é", 100_000)}
	require.EqualError(t, visuals.ValidateRule(rule, visuals.RuleContext{}),
		`the asset "a`+strings.Repeat("é", 127)+`…" is not declared by the pack`)
}
