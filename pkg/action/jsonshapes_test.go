package action_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

// Each declared shape is checked against what the type's own encoder writes for samples that its own decoder accepts:
// every declared member is in some encoding, a member that is not optional is in all of them, and no encoding has a
// member that is not declared.
func TestDeclaredJSONShapesAreWhatTheEncodersWrite(t *testing.T) {
	t.Run("Preview", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[action.Preview](
			`{"changes":[],"warnings":[],"blockers":[]}`,
			`{"changes":[{"path":"/spec/replicas","op":"replace","before":"1","after":"2"},{"path":"/a","op":"remove"}],`+
				`"warnings":["w"],"blockers":["b"]}`,
		))
	})
	t.Run("AffectedFrame", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[action.AffectedFrame](
			`{"sequence":1,"resources":[{"type":"pods","scope":[{"dimension":"namespace","value":"a"}],`+
				`"id":"x","incarnation":"i","disposition":"accepted"}],"final":false}`,
			`{"sequence":2,"resources":[],"final":true}`,
		))
	})
	t.Run("Scalar", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[action.Scalar](
			`{"kind":"null"}`, `{"kind":"bool","value":true}`, `{"kind":"string","value":"x"}`,
		))
	})
	t.Run("Schema", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[action.Schema](
			`{"type":"object"}`,
			`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"description":"d",`+
				`"additionalProperties":false}`,
		))
	})
	t.Run("SchemaProperty", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[action.SchemaProperty](
			`{"type":"string"}`,
			`{"type":"string","description":"d","enum":["x","y"],"minLength":1}`,
			`{"type":"number","minimum":0,"maximum":10}`,
			`{"type":"array","items":{"type":"string"}}`,
			`{"type":"object","properties":{"b":{"type":"boolean"}},"required":["b"],"additionalProperties":false}`,
		))
	})
}

// What an encoder writes inside a list is checked too: an affected resource that spells `incarnation` another way is a
// change of the wire, though the frame's own members are the same.
func TestANestedMemberOfARealEncodingIsChecked(t *testing.T) {
	encodings, err := jsonshape.RoundTrip[action.AffectedFrame](
		`{"sequence":1,"resources":[{"type":"pods","scope":[{"dimension":"namespace","value":"a"}],` +
			`"id":"x","incarnation":"i","disposition":"accepted"}],"final":false}`)
	require.NoError(t, err)
	shape, ok := jsonshape.Lookup(reflect.TypeFor[action.AffectedFrame]())
	require.True(t, ok)
	require.NoError(t, jsonshape.Check(shape, encodings...))

	renamed := []byte(strings.Replace(string(encodings[0]), `"incarnation"`, `"incarnatio"`, 1))
	require.ErrorContains(t, jsonshape.Check(shape, renamed), `"incarnatio"`)
	scoped := []byte(strings.Replace(string(encodings[0]), `"dimension"`, `"dimensions"`, 1))
	require.ErrorContains(t, jsonshape.Check(shape, scoped), `"dimensions"`)
}

// A declaration that is wrong is found: a member left out, a member that is not always written declared as required,
// and a member that is never written.
func TestAWrongDeclarationIsFound(t *testing.T) {
	encodings, err := jsonshape.RoundTrip[action.Preview](`{"changes":[],"warnings":[],"blockers":[]}`)
	require.NoError(t, err)
	shape, ok := jsonshape.Lookup(reflect.TypeFor[action.Preview]())
	require.True(t, ok)

	without := jsonshape.Shape{Members: shape.Members[:2]}
	require.ErrorContains(t, jsonshape.Check(without, encodings...), `"blockers"`)
	members := append(append([]jsonshape.Member{}, shape.Members...), jsonshape.Member{Name: "extra"})
	extra := jsonshape.Shape{Members: members}
	require.ErrorContains(t, jsonshape.Check(extra, encodings...), `"extra" is in no encoding`)
	require.NoError(t, jsonshape.Check(shape, encodings...))
}
