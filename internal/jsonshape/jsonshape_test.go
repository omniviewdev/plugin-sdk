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

type nestedItem struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
}

type nestedOuter struct{}

// treeNode refers to itself, to make a document as deep as a test likes.
type treeNode struct {
	Name     string      `json:"name"`
	Children []*treeNode `json:"children,omitempty"`
}

type treeHolder struct{}

//nolint:gochecknoinits // The declarations the tests below check encodings against.
func init() {
	jsonshape.Declare(reflect.TypeFor[nestedOuter](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "items", Of: reflect.TypeFor[[]nestedItem](), Optional: true},
		{Name: "byName", Of: reflect.TypeFor[map[string]nestedItem](), Optional: true},
		{Name: "one", Of: reflect.TypeFor[*nestedItem](), Optional: true},
	}})
	jsonshape.Declare(reflect.TypeFor[treeHolder](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "root", Of: reflect.TypeFor[treeNode]()},
	}})
}

// The members of what a member holds are checked too, through lists, maps and pointers: a rename inside an array
// element changes the wire and must change the test, though the outer member is still an array.
func TestCheckValidatesNestedMembers(t *testing.T) {
	outer, ok := jsonshape.Lookup(reflect.TypeFor[nestedOuter]())
	require.True(t, ok)
	good := `{"items":[{"name":"a"},{"name":"b","note":"n"}],"byName":{"k":{"name":"c"}},"one":{"name":"d"}}`
	require.NoError(t, jsonshape.Check(outer, encode(good)...))

	cases := map[string]struct{ encoding, message string }{
		"a member renamed in an array element":     {`{"items":[{"nam":"a"}]}`, `"nam"`},
		"a member renamed in a map value":          {`{"byName":{"k":{"nam":"a"}}}`, `"nam"`},
		"a member renamed in a pointer":            {`{"one":{"nam":"a"}}`, `"nam"`},
		"a required member left out of an element": {`{"items":[{"name":"a"},{"note":"n"}]}`, `"name" is not optional`},
		"a nested member of the wrong kind":        {`{"items":[{"name":1}]}`, `"name" is a number`},
		"an element that is not an object":         {`{"items":[1]}`, "not a JSON object"},
		"an undeclared member in a deep element":   {`{"items":[{"name":"a","extra":1}]}`, `"extra"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, jsonshape.Check(outer, encode(c.encoding)...), c.message)
		})
	}

	// Null is what an absent pointer or list writes and is not checked.
	require.NoError(t, jsonshape.Check(outer, encode(`{"items":null,"byName":null,"one":null}`)...))
}

// The walk into what a member holds is bounded: a document as deep as a hostile one is checked to a fixed depth and
// then left, and a mistake inside the bound is still found.
func TestCheckNestedDepthIsBounded(t *testing.T) {
	holder, ok := jsonshape.Lookup(reflect.TypeFor[treeHolder]())
	require.True(t, ok)
	deep := `{"name":"leaf"}`
	for range 2000 {
		deep = `{"name":"n","children":[` + deep + `]}`
	}
	require.NoError(t, jsonshape.Check(holder, encode(`{"root":`+deep+`}`)...))
	require.ErrorContains(t,
		jsonshape.Check(holder, encode(`{"root":{"name":"n","children":[{"nam":"x"}]}}`)...), `"nam"`)
}

type privateWire struct {
	Kept string `json:"kept"`
}

// A wire type that is private to its package is declared under a name, and found by that name.
func TestAPrivateWireIsFoundByName(t *testing.T) {
	wire := reflect.TypeFor[privateWire]()
	jsonshape.DeclareWire("pkg/example.privateWire", wire, jsonshape.Tags(wire))
	found, ok := jsonshape.Wire("pkg/example.privateWire")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[privateWire](), found)
	_, ok = jsonshape.Wire("pkg/example.other")
	require.False(t, ok)
	_, declared := jsonshape.Lookup(found)
	require.True(t, declared, "a wire is a declared type too")
	require.Panics(t, func() {
		jsonshape.DeclareWire("pkg/example.privateWire", reflect.TypeFor[neverDeclared](), jsonshape.Shape{Value: "any"})
	})
}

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
