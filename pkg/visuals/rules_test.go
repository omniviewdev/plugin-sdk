package visuals_test

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

func podRule(id string, when ...visuals.Selector) visuals.Rule {
	return visuals.Rule{
		ID:     id,
		Target: visuals.Target{Provider: "fixture", Type: "pods"},
		When:   when,
		Style:  visuals.Style{Tone: visuals.ToneRed},
	}
}

func TestOnlyAUserRuleNeedsTheUserPrefix(t *testing.T) {
	user := visuals.RuleContext{User: true}
	require.NoError(t, visuals.ValidateRule(podRule("user/a"), user))
	require.EqualError(t, visuals.ValidateRule(podRule("a"), user),
		`the id is not "user/" followed by letters, digits and . _ : / -`)
	require.NoError(t, visuals.ValidateRule(podRule("a"), visuals.RuleContext{}))
}

// A rule built in Go can hold values that no JSON document can.
func TestValuesThatNoDocumentHoldsAreRefused(t *testing.T) {
	var unset visuals.Scalar
	notFinite := []visuals.Scalar{visuals.NumberScalar(math.NaN()), visuals.NumberScalar(math.Inf(1))}
	for _, value := range notFinite {
		rule := podRule("a", visuals.Selector{Field: "name", Op: visuals.OpEq, Value: &value})
		require.EqualError(t, visuals.ValidateRule(rule, visuals.RuleContext{}), "condition 1: a number is not finite")
	}
	rule := podRule("a", visuals.Selector{Field: "name", Op: visuals.OpIn, Values: []visuals.Scalar{unset}})
	require.EqualError(t, visuals.ValidateRule(rule, visuals.RuleContext{}),
		"condition 1: a value is a string, a number or a boolean")
}

func TestScalarIsThePlainJSONValue(t *testing.T) {
	cases := []struct {
		json   string
		kind   visuals.ScalarKind
		text   string
		number float64
		again  string
	}{
		{json: `"a"`, kind: visuals.ScalarString, text: "a", again: `"a"`},
		{json: `""`, kind: visuals.ScalarString, again: `""`},
		{json: ` 3.5 `, kind: visuals.ScalarNumber, number: 3.5, again: `3.5`},
		{json: `-0`, kind: visuals.ScalarNumber, again: `0`},
		{json: `true`, kind: visuals.ScalarBool, number: 1, again: `true`},
		{json: `false`, kind: visuals.ScalarBool, again: `false`},
	}
	for _, c := range cases {
		var value visuals.Scalar
		require.NoError(t, value.UnmarshalJSON([]byte(c.json)), c.json)
		require.Equal(t, c.kind, value.Kind(), c.json)
		require.Equal(t, c.text, value.Text(), c.json)
		require.InDelta(t, c.number, value.Number(), 0, c.json)
		data, err := json.Marshal(value)
		require.NoError(t, err)
		require.Equal(t, c.again, string(data))
	}
	require.Equal(t, visuals.NumberScalar(0), visuals.NumberScalar(math.Copysign(0, -1)))
	for _, bad := range []string{``, `null`, `[]`, `{}`, `tru`, `"a`} {
		var value visuals.Scalar
		require.Error(t, value.UnmarshalJSON([]byte(bad)), bad)
	}
	var unset visuals.Scalar
	_, err := json.Marshal(unset)
	require.Error(t, err)
}

func TestPackIDIsAPluginAndAName(t *testing.T) {
	for _, id := range []string{"kubernetes/icons", "a.B_c-1/x/y:z"} {
		require.True(t, visuals.ValidPackID(id), id)
	}
	for _, id := range []string{"", "icons", "/icons", "a/", "a b/icons", "a/i cons"} {
		require.False(t, visuals.ValidPackID(id), id)
	}
}
