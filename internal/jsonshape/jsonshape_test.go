package jsonshape_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
)

type tagged struct {
	ID      string  `json:"id"`
	Note    string  `json:"note,omitempty"`
	Skipped string  `json:"-"`
	Count   *uint32 `json:"count,omitzero"`
	Plain   bool
	private int
}

// Tags is the shape encoding/json gives a struct, and a struct that writes its tags is checked against itself.
func TestTagsAreTheShapeOfAStruct(t *testing.T) {
	_ = tagged{}.private
	shape := jsonshape.Tags(reflect.TypeFor[tagged]())
	names := map[string]bool{}
	for _, member := range shape.Members {
		names[member.Name] = member.Optional
	}
	require.Equal(t, map[string]bool{"id": false, "note": true, "count": true, "Plain": false}, names)
	jsonshape.DeclareTags(reflect.TypeFor[tagged]())
	require.NoError(t, jsonshape.VerifyValues(tagged{ID: "a", Note: "n", Count: new(uint32(1))}, tagged{ID: "b"}))
}

func encode(values ...string) [][]byte {
	out := make([][]byte, len(values))
	for i, value := range values {
		out[i] = []byte(value)
	}
	return out
}

// Check finds each way a declaration can be wrong, and says which member or kind, never a value.
func TestCheckFindsWhatADeclarationGetsWrong(t *testing.T) {
	str := reflect.TypeFor[string]()
	shape := jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "state", Of: str},
		{Name: "value", Optional: true},
		{Name: "count", Of: reflect.TypeFor[int](), Optional: true},
	}}
	require.NoError(t, jsonshape.Check(shape, encode(`{"state":"a","value":1,"count":2}`, `{"state":"b"}`)...))

	cases := map[string]struct {
		encodings [][]byte
		message   string
	}{
		"an undeclared member":                  {encode(`{"state":"a","extra":1}`), `"extra"`},
		"a member in another case":              {encode(`{"State":"a"}`), `"State"`},
		"a required member left out":            {encode(`{"state":"a"}`, `{"value":1}`), `"state" is not optional`},
		"a declared member no encoding has":     {encode(`{"state":"a"}`), `"value" is in no encoding`},
		"a member of the wrong kind":            {encode(`{"state":5,"value":1,"count":1}`), `"state" is a number`},
		"an encoding that is not an object":     {encode(`[1]`), "not a JSON object"},
		"a member of the wrong kind, a number":  {encode(`{"state":"a","value":1,"count":"x"}`), `"count" is a string`},
		"no encoding to check against":          {nil, "no encoding"},
		"an encoding that is not JSON at all":   {encode(`{`), "not a JSON object"},
		"an encoding with a member twice is ok": {encode(`{"state":"a","value":1,"count":1}`), ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := jsonshape.Check(shape, c.encodings...)
			if c.message == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, c.message)
		})
	}

	t.Run("a value that is not an object", func(t *testing.T) {
		scalar := jsonshape.Shape{Value: "string|number"}
		require.NoError(t, jsonshape.Check(scalar, encode(`"a"`, `1`)...))
		require.ErrorContains(t, jsonshape.Check(scalar, encode(`true`)...), "not of the kinds string|number")
		require.NoError(t, jsonshape.Check(jsonshape.Shape{Value: "any"}, encode(`null`, `{}`)...))
	})
}

type (
	declaredTwice struct{}
	neverDeclared struct{}
)

// A type is declared once: the declaration is next to the type's one encoder.
func TestATypeIsDeclaredOnce(t *testing.T) {
	jsonshape.Declare(reflect.TypeFor[declaredTwice](), jsonshape.Shape{Value: "string"})
	require.Panics(t, func() { jsonshape.Declare(reflect.TypeFor[declaredTwice](), jsonshape.Shape{Value: "number"}) })
	shape, ok := jsonshape.Lookup(reflect.TypeFor[declaredTwice]())
	require.True(t, ok)
	require.Equal(t, "string", shape.Value)
	_, ok = jsonshape.Lookup(reflect.TypeFor[neverDeclared]())
	require.False(t, ok)
}
