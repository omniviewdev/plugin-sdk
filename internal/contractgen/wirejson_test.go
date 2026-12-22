package contractgen_test

import (
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// jsonRaw writes itself, so its tags and fields say nothing of the wire; it declares its shape.
type jsonRaw []byte

func (jsonRaw) MarshalJSON() ([]byte, error) { return []byte(`"raw"`), nil }

// jsonUndeclared writes itself and declares nothing.
type jsonUndeclared struct{ Hidden int }

func (jsonUndeclared) MarshalJSON() ([]byte, error) { return []byte(`{"a":1}`), nil }

// jsonObject writes itself as an object whose members are not its fields.
type jsonObject struct{}

func (jsonObject) MarshalJSON() ([]byte, error) { return []byte(`{"state":"x"}`), nil }

type jsonInner struct {
	N int `json:"n"`
}

type jsonEmbedded struct {
	FromEmbedded string `json:"fromEmbedded,omitempty"`
}

type jsonFixture struct {
	jsonEmbedded

	ID      string            `json:"id"`
	Note    string            `json:"note,omitempty"`
	Tags    []string          `json:"tags"`
	Inner   jsonInner         `json:"inner"`
	Pointer *jsonInner        `json:"pointer,omitempty"`
	Labels  map[string]string `json:"labels"`
	Hidden  string            `json:"-"`
	Raw     jsonRaw           `json:"raw"`
	Object  jsonObject        `json:"object"`
	When    time.Time         `json:"when"`
	Any     any               `json:"any"`
	Count   uint32            `json:"count,omitzero"`
	Plain   bool              // no tag: the field name is the property
	private int
}

//nolint:gochecknoinits // The declaration is what the generator reads, next to the type, as a real encoder's is.
func init() {
	jsonshape.Declare(reflect.TypeFor[jsonRaw](), jsonshape.Shape{Value: "string"})
	jsonshape.Declare(reflect.TypeFor[jsonObject](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "state", Of: reflect.TypeFor[string]()},
		{Name: "detail", Of: reflect.TypeFor[jsonInner](), Optional: true},
	}})
}

func wireItems(t *testing.T, roots ...contractgen.WireJSONRoot) []string {
	t.Helper()
	items, err := contractgen.WireJSONItems(roots)
	require.NoError(t, err)
	return items
}

// A type that travels as JSON is read from the Go type: the tag decides the name, omitempty makes it optional, the
// type is part of the item, nested types are walked, an embedded struct is inline, a field the encoder skips is not a
// property, a type that writes itself is read from its declared shape and not from its fields, and a type of the
// standard library that writes itself is a leaf.
func TestWireJSONItemsAreTheTags(t *testing.T) {
	_ = jsonFixture{}.private
	require.ElementsMatch(t, []string{
		"prop:contractgen_test.jsonFixture.id:string",
		"prop:contractgen_test.jsonFixture.note:string:optional",
		"prop:contractgen_test.jsonFixture.tags:[]string",
		"prop:contractgen_test.jsonFixture.inner:contractgen_test.jsonInner",
		"prop:contractgen_test.jsonFixture.pointer:contractgen_test.jsonInner:optional",
		"prop:contractgen_test.jsonFixture.labels:map[string]string",
		"prop:contractgen_test.jsonFixture.raw:contractgen_test.jsonRaw",
		"prop:contractgen_test.jsonFixture.object:contractgen_test.jsonObject",
		"prop:contractgen_test.jsonFixture.when:custom:time.Time",
		"prop:contractgen_test.jsonFixture.any:any",
		"prop:contractgen_test.jsonFixture.count:uint32:optional",
		"prop:contractgen_test.jsonFixture.Plain:bool",
		"prop:contractgen_test.jsonFixture.fromEmbedded:string:optional",
		"prop:contractgen_test.jsonInner.n:int",
		"prop:contractgen_test.jsonRaw.@:string",
		"prop:contractgen_test.jsonObject.state:string",
		"prop:contractgen_test.jsonObject.detail:contractgen_test.jsonInner:optional",
	}, wireItems(t, contractgen.WireJSONRoot{Type: reflect.TypeFor[jsonFixture]()}))
}

// A type that writes itself and has declared no shape is an error that names it: its tags would state what it does not
// write.
func TestAnUndeclaredEncoderIsAnError(t *testing.T) {
	_, err := contractgen.WireJSONItems([]contractgen.WireJSONRoot{{Type: reflect.TypeFor[jsonUndeclared]()}})
	require.ErrorContains(t, err, "jsonUndeclared")
	_, err = contractgen.WireJSONItems([]contractgen.WireJSONRoot{{Type: reflect.TypeFor[[]map[string]*jsonUndeclared]()}})
	require.ErrorContains(t, err, "jsonUndeclared", "a type in a container is found too")
	type holder struct {
		Inner jsonUndeclared `json:"inner"`
	}
	_, err = contractgen.WireJSONItems([]contractgen.WireJSONRoot{{Type: reflect.TypeFor[holder]()}})
	require.ErrorContains(t, err, "jsonUndeclared", "a type in a field is found too")
}

// A root that is a list or a pointer is walked to its element, and a type that refers to itself is walked once; an
// embedded struct that embeds another is flattened to any depth without looping.
func TestWireJSONWalksListsPointersAndCycles(t *testing.T) {
	type node struct {
		Name     string  `json:"name"`
		Children []*node `json:"children,omitempty"`
	}
	require.ElementsMatch(t, []string{
		"prop:tree.Node.name:string",
		"prop:tree.Node.children:[]contractgen_test.node:optional",
	}, wireItems(t, contractgen.WireJSONRoot{Name: "tree.Node", Type: reflect.TypeFor[[]*node]()}))

	type twin struct {
		Other *twin `json:"other,omitempty"`
		Peers map[string][]*twin
	}
	require.NotEmpty(t, wireItems(t, contractgen.WireJSONRoot{Type: reflect.TypeFor[twin]()}))

	type level3 struct{ C string }
	type level2 struct {
		level3
		B string
	}
	type level1 struct {
		level2
		A string
	}
	require.ElementsMatch(t, []string{
		"prop:contractgen_test.level1.A:string", "prop:contractgen_test.level1.B:string",
		"prop:contractgen_test.level1.C:string",
	}, wireItems(t, contractgen.WireJSONRoot{Type: reflect.TypeFor[level1]()}))
}

// The shape of a property is part of the item, so a removal, a rename, a retype and a change of optional all take the
// old key away: each is reported missing and named by the baseline check, as a proto break is.
func TestAWireJSONBreakNamesTheItem(t *testing.T) {
	const id, nameKey = "sdk/metric-finite@2", "prop:wire.Query.name:string"
	type shape = []reflect.StructField
	field := func(name string, kind reflect.Type, tag string) reflect.StructField {
		return reflect.StructField{Name: name, Type: kind, Tag: reflect.StructTag(tag)}
	}
	str, number := reflect.TypeFor[string](), reflect.TypeFor[int]()
	base := shape{
		field("ID", str, `json:"id"`), field("Limit", number, `json:"limit,omitempty"`), field("Name", str, `json:"name"`),
	}

	generate := func(root fs.FS, fields shape) contractgen.Result {
		query := []contractgen.WireJSONRoot{{Name: "wire.Query", Type: reflect.StructOf(fields)}}
		result, err := contractgen.GenerateFrom(root, []contractgen.Source{{
			Native: "MetricFiniteWire",
			Items:  func(fs.FS) ([]string, error) { return contractgen.WireJSONItems(query) },
		}})
		require.NoError(t, err)
		return result
	}
	first := generate(fstest.MapFS{}, base)
	committed, baseline := fstest.MapFS{}, map[string]contract.Snapshot{}
	for name, data := range first.Files {
		committed[name] = &fstest.MapFile{Data: data}
	}
	for _, snapshot := range first.Snapshots {
		baseline[snapshot.ID] = snapshot
	}

	cases := map[string]struct {
		fields shape
		lost   string
	}{
		"a property removed": {shape{base[0], base[1]}, nameKey},
		"a property renamed": {shape{base[0], base[1], field("Name", str, `json:"title"`)}, nameKey},
		"a property retyped": {shape{base[0], base[1], field("Name", number, `json:"name"`)}, nameKey},
		"a property made required": {
			shape{base[0], field("Limit", number, `json:"limit"`), base[2]}, "prop:wire.Query.limit:int:optional",
		},
		"a property made optional": {shape{base[0], base[1], field("Name", str, `json:"name,omitempty"`)}, nameKey},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			second := generate(committed, c.fields)
			require.Equal(t, map[string][]string{id: {c.lost}}, second.Missing)
			edited := snapshotNamed(t, second, id)
			edited.Items = slices.DeleteFunc(slices.Clone(edited.Items), func(item contract.Item) bool {
				return item.Key == c.lost
			})
			problems := contractgen.Against([]contract.Snapshot{edited}, baseline)
			require.True(t, slices.ContainsFunc(problems, func(p string) bool {
				return strings.Contains(p, id) && strings.Contains(p, c.lost)
			}), "%v", problems)
		})
	}

	t.Run("a property added", func(t *testing.T) {
		second := generate(committed, append(slices.Clone(base), field("Extra", str, `json:"extra,omitempty"`)))
		require.Empty(t, second.Missing)
		require.Empty(t, contractgen.Against(second.Snapshots, baseline))
		require.Contains(t, snapshotNamed(t, second, id).Items,
			contract.Item{Key: "prop:wire.Query.extra:string:optional", Since: 1})
	})
}

// The snapshots hold the properties of what the JSON fields carry, of the surface that owns each field, and no other
// surface has a property.
func TestWireJSONSnapshotsHoldWhatTheFieldsCarry(t *testing.T) {
	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	keys := func(id string) []string {
		var out []string
		for _, item := range snapshotNamed(t, result, id).Items {
			out = append(out, item.Key)
		}
		return out
	}
	resource := keys("sdk/resource@5")
	for _, want := range []string{
		"prop:types.Connection.", "prop:types.ConnectionStatus.", "prop:action.Descriptor.", "prop:action.Preview.",
		"prop:action.AffectedFrame.", "prop:resourcev2.ActivityPresentation.", "prop:resourcev2.RelationshipExtractor.",
		"prop:resourcev2.ConnectionMetadataEntry.", "prop:resourcev2.ActionAccessRequest.",
		"prop:resourcev2.ActionAccess.", "prop:resourcev2.ResourceDefinition.",
	} {
		require.True(t, slices.ContainsFunc(resource, func(k string) bool { return strings.HasPrefix(k, want) }), want)
	}
	activity := keys("sdk/activity@1")
	require.True(t, slices.ContainsFunc(activity, func(k string) bool {
		return strings.HasPrefix(k, "prop:activity.ReportTaskRequest.")
	}))

	owners := map[string]bool{"sdk/resource@5": true, "sdk/activity@1": true}
	for _, snapshot := range result.Snapshots {
		if owners[snapshot.ID] {
			continue
		}
		for _, item := range snapshot.Items {
			require.False(t, strings.HasPrefix(item.Key, "prop:"), "%s: %s", snapshot.ID, item.Key)
		}
	}
}
