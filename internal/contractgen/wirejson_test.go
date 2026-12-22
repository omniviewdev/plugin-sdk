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
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// jsonRaw writes itself, so its tags and fields say nothing of the wire.
type jsonRaw []byte

func (jsonRaw) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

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
	When    time.Time         `json:"when"`
	Any     any               `json:"any"`
	Count   uint32            `json:"count,omitzero"`
	Plain   bool              // no tag: the field name is the property
	private int
}

// A type that travels as JSON is read from the Go type: the tag decides the name, omitempty makes it optional, the
// type is part of the item, nested types are walked, an embedded struct is inline, and a field the encoder skips is not
// a property.
func TestWireJSONItemsAreTheTags(t *testing.T) {
	_ = jsonFixture{}.private
	require.ElementsMatch(t, []string{
		"prop:contractgen_test.jsonFixture.id:string",
		"prop:contractgen_test.jsonFixture.note:string:optional",
		"prop:contractgen_test.jsonFixture.tags:[]string",
		"prop:contractgen_test.jsonFixture.inner:contractgen_test.jsonInner",
		"prop:contractgen_test.jsonFixture.pointer:contractgen_test.jsonInner:optional",
		"prop:contractgen_test.jsonFixture.labels:map[string]string",
		"prop:contractgen_test.jsonFixture.raw:custom:contractgen_test.jsonRaw",
		"prop:contractgen_test.jsonFixture.when:custom:time.Time",
		"prop:contractgen_test.jsonFixture.any:any",
		"prop:contractgen_test.jsonFixture.count:uint32:optional",
		"prop:contractgen_test.jsonFixture.Plain:bool",
		"prop:contractgen_test.jsonFixture.fromEmbedded:string:optional",
		"prop:contractgen_test.jsonInner.n:int",
	}, contractgen.WireJSONItems([]contractgen.WireJSONRoot{{Type: reflect.TypeFor[jsonFixture]()}}))
}

// A root that is a list or a pointer is walked to its element, and a type that refers to itself is walked once.
func TestWireJSONWalksListsPointersAndCycles(t *testing.T) {
	type node struct {
		Name     string  `json:"name"`
		Children []*node `json:"children,omitempty"`
	}
	items := contractgen.WireJSONItems([]contractgen.WireJSONRoot{{Name: "tree.Node", Type: reflect.TypeFor[[]*node]()}})
	require.ElementsMatch(t, []string{
		"prop:tree.Node.name:string",
		"prop:tree.Node.children:[]contractgen_test.node:optional",
	}, items)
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
			Items:  func(fs.FS) ([]string, error) { return contractgen.WireJSONItems(query), nil },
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

// The roots are Go types of the SDK that a proto message carries as JSON in bytes: the snapshots hold their
// properties, and no root is left out of the surface it travels with.
func TestWireJSONSnapshotsHoldTheRealTypes(t *testing.T) {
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
		"prop:resourcev2.ResourceAddress.",
		"prop:resourcev2.ScopeConstraint.",
		"prop:resourcev2.ConnectionMetadataSnapshot.",
		"prop:resourcev2.ActivityPresentation.",
		"prop:action.Descriptor.",
		"prop:types.Connection.",
	} {
		require.True(t, slices.ContainsFunc(resource, func(k string) bool { return strings.HasPrefix(k, want) }), want)
	}
	finite := keys("sdk/metric-finite@2")
	require.Contains(t, finite, "prop:metric.FiniteMetricDescriptor.range_reuse:bool:optional")
	require.Contains(t, finite, "prop:metric.MetricSourceRef.plugin_id:string")

	// Nothing but properties of these types is in a wire-json item of another surface.
	for _, snapshot := range result.Snapshots {
		if snapshot.ID == "sdk/resource@5" || snapshot.ID == "sdk/metric-finite@2" {
			continue
		}
		for _, item := range snapshot.Items {
			require.False(t, strings.HasPrefix(item.Key, "prop:"), "%s: %s", snapshot.ID, item.Key)
		}
	}
}
