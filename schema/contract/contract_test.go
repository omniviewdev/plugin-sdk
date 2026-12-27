package contract_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

//nolint:gochecknoglobals // A table.
var formats = []string{"index", "facts", "verify-report", "ui-facts", "describe", "check-report"}

func compile(t *testing.T, format string) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(format, "v1.json"))
	require.NoError(t, err)
	var document any
	require.NoError(t, json.Unmarshal(data, &document))
	location := "https://omniview.dev/schema/contract/" + format + "/v1.json"
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(location, document))
	schema, err := compiler.Compile(location)
	require.NoError(t, err)
	return schema
}

func load(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, json.Unmarshal(data, &document))
	return document
}

func TestExamplesValidate(t *testing.T) {
	for _, format := range formats {
		t.Run(format, func(t *testing.T) {
			schema := compile(t, format)
			examples, err := filepath.Glob(filepath.Join(format, "examples", "*.json"))
			require.NoError(t, err)
			require.NotEmpty(t, examples)
			for _, example := range examples {
				require.NoError(t, schema.Validate(load(t, example)), example)
			}
		})
	}
}

// object, list, text and whole narrow a decoded JSON value, failing the test on a mismatch.
func object(t *testing.T, value any) map[string]any {
	t.Helper()
	result, ok := value.(map[string]any)
	require.True(t, ok, "not an object: %v", value)
	return result
}

func list(t *testing.T, value any) []any {
	t.Helper()
	result, ok := value.([]any)
	require.True(t, ok, "not an array: %v", value)
	return result
}

func text(t *testing.T, value any) string {
	t.Helper()
	result, ok := value.(string)
	require.True(t, ok, "not a string: %v", value)
	return result
}

func whole(t *testing.T, value any) int {
	t.Helper()
	result, ok := value.(float64)
	require.True(t, ok, "not a number: %v", value)
	return int(result)
}

// TestFactsRequiredMatchesIndex checks the rule the facts schema describes:
// required is the highest since over the listed items. Every surface the
// index examples define must also contain each listed item at a revision the
// index reaches. Surfaces absent from the examples (reserved ones such as
// host/access@1) are not checked.
func TestFactsRequiredMatchesIndex(t *testing.T) {
	since := map[string]map[string]int{}
	revision := map[string]int{}
	indexes, err := filepath.Glob(filepath.Join("index", "examples", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, indexes)
	for _, path := range indexes {
		for _, s := range list(t, load(t, path)["surfaces"]) {
			surface := object(t, s)
			id := text(t, surface["id"])
			revision[id] = whole(t, surface["revision"])
			since[id] = map[string]int{}
			for _, i := range list(t, surface["items"]) {
				item := object(t, i)
				since[id][text(t, item["key"])] = whole(t, item["since"])
			}
		}
	}
	examples, err := filepath.Glob(filepath.Join("facts", "examples", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, examples)
	checked := 0
	for _, path := range examples {
		for _, u := range list(t, load(t, path)["uses"]) {
			use := object(t, u)
			id := text(t, use["surface"])
			known, listed := since[id]
			if !listed {
				continue
			}
			highest := 0
			for _, k := range list(t, use["items"]) {
				key := text(t, k)
				introduced, found := known[key]
				require.True(t, found, "%s: %s is not an item of %s in the index examples", path, key, id)
				highest = max(highest, introduced)
			}
			require.Equal(t, highest, whole(t, use["required"]), "%s: required for %s", path, id)
			require.LessOrEqual(t, highest, revision[id], "%s: %s is above the index revision", path, id)
			checked++
		}
	}
	require.NotZero(t, checked)
}

func TestSchemasAccept(t *testing.T) {
	const (
		sdkIndex = "index/examples/sdk.json"
		hostIdx  = "index/examples/host.json"
		facts    = "facts/examples/backend-and-ui.json"
	)
	cases := []struct {
		name    string
		example string
		mutate  func(*testing.T, map[string]any)
	}{
		{"index: committed build without commit", sdkIndex, func(t *testing.T, d map[string]any) {
			delete(object(t, d["build"]), "commit")
		}},
		{"index: combined kinds", hostIdx, func(_ *testing.T, d map[string]any) {
			first(d, "surfaces")["kind"] = []any{"proto", "traits", "frame"}
		}},
		{"facts: development SDK build", facts, func(t *testing.T, d map[string]any) {
			object(t, d["built"])["sdk"] = "(devel)"
		}},
		{"facts: pseudo-version SDK build", facts, func(t *testing.T, d map[string]any) {
			object(t, d["built"])["sdk"] = "v0.44.1-0.20261201000000-220cc97abcde"
		}},
	}
	schemas := map[string]*jsonschema.Schema{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			format := filepath.Dir(filepath.Dir(c.example))
			schema, ok := schemas[format]
			if !ok {
				schema = compile(t, format)
				schemas[format] = schema
			}
			document := load(t, c.example)
			c.mutate(t, document)
			require.NoError(t, schema.Validate(document))
		})
	}
}

// uiPath gives the first file of a UI facts document another path.
func uiPath(path string) func(map[string]any) {
	return func(d map[string]any) { first(d, "files")["path"] = path }
}

// first returns the first element of the array stored under key.
func first(document map[string]any, key string) map[string]any {
	return document[key].([]any)[0].(map[string]any)
}

// member returns the object stored under key, or the object at index path[0] of the array stored under key.
func member(document map[string]any, key string, path ...int) map[string]any {
	if len(path) == 0 {
		result, _ := document[key].(map[string]any)
		return result
	}
	elements, _ := document[key].([]any)
	result, _ := elements[path[0]].(map[string]any)
	return result
}

func TestSchemasRefuse(t *testing.T) {
	cases := []struct {
		name    string
		example string
		mutate  func(map[string]any)
	}{
		{"index: other format", "index/examples/host.json", func(d map[string]any) { d["format"] = "omniview.contract-index/v2" }},
		{"index: surface id without a major", "index/examples/host.json", func(d map[string]any) { first(d, "surfaces")["id"] = "host/kit" }},
		{"index: item without since", "index/examples/host.json", func(d map[string]any) {
			delete(first(first(d, "surfaces"), "items"), "since")
		}},
		{"index: negative revision", "index/examples/host.json", func(d map[string]any) { first(d, "surfaces")["revision"] = -1 }},
		{"index: unknown direction", "index/examples/host.json", func(d map[string]any) { first(d, "surfaces")["direction"] = "sideways" }},
		{"index: malformed build commit", "index/examples/sdk.json", func(d map[string]any) {
			member(d, "build")["commit"] = "HEAD"
		}},
		{"index: kind as a string", "index/examples/host.json", func(d map[string]any) {
			first(d, "surfaces")["kind"] = "ts"
		}},
		{"index: empty kind list", "index/examples/host.json", func(d map[string]any) {
			first(d, "surfaces")["kind"] = []any{}
		}},
		{"index: duplicate kind", "index/examples/host.json", func(d map[string]any) {
			first(d, "surfaces")["kind"] = []any{"ts", "ts"}
		}},
		{"index: unknown kind", "index/examples/host.json", func(d map[string]any) {
			first(d, "surfaces")["kind"] = []any{"ts", "graphql"}
		}},
		{"facts: sdk not a version", "facts/examples/backend-and-ui.json", func(d map[string]any) {
			member(d, "built")["sdk"] = "latest"
		}},
		{"facts: malformed access digest", "facts/examples/backend-and-ui.json", func(d map[string]any) {
			member(d, "uses", 2)["digest"] = "sha256:abc"
		}},
		{"facts: other format", "facts/examples/backend-and-ui.json", func(d map[string]any) { d["format"] = "omniview.plugin-facts/v2" }},
		{"facts: uses entry without required", "facts/examples/backend-and-ui.json", func(d map[string]any) { delete(first(d, "uses"), "required") }},
		{"facts: unknown field", "facts/examples/backend-and-ui.json", func(d map[string]any) { d["minIdeVersion"] = "0.30.0" }},
		{"facts: short binary hash", "facts/examples/backend-and-ui.json", func(d map[string]any) { first(d, "binaries")["sha256"] = "abc" }},
		{"facts: duplicate item", "facts/examples/backend-and-ui.json", func(d map[string]any) {
			first(d, "uses")["items"] = []any{"op:ancillary.describe", "op:ancillary.describe"}
		}},
		{"ui: a path above assets", "ui-facts/examples/pages.json", uiPath("assets/../a.js")},
		{"ui: a dot segment", "ui-facts/examples/pages.json", uiPath("assets/./a.js")},
		{"ui: an empty segment", "ui-facts/examples/pages.json", uiPath("assets//a.js")},
		{"ui: a trailing slash", "ui-facts/examples/pages.json", uiPath("assets/a/")},
		{"ui: a path elsewhere", "ui-facts/examples/pages.json", uiPath("other/a.js")},
		{"ui: a backslash", "ui-facts/examples/pages.json", uiPath(`assets/a\b.js`)},
		{"ui: a control character", "ui-facts/examples/pages.json", uiPath("assets/a\x1b.js")},
		{"ui: a long path", "ui-facts/examples/pages.json", uiPath("assets/" + strings.Repeat("a", 512))},
		{"ui: a long version", "ui-facts/examples/pages.json", func(d map[string]any) {
			member(d, "built")["kit"] = strings.Repeat("1", 129)
		}},
		{"ui: a long plugin id", "ui-facts/examples/pages.json", func(d map[string]any) {
			d["pluginId"] = strings.Repeat("a", 64)
		}},
		{"ui: too many files", "ui-facts/examples/pages.json", func(d map[string]any) {
			d["files"] = slices.Repeat([]any{first(d, "files")}, 4097)
		}},
		{"ui: too many uses", "ui-facts/examples/pages.json", func(d map[string]any) {
			d["uses"] = slices.Repeat([]any{first(d, "uses")}, 1025)
		}},
		{"ui: too many items", "ui-facts/examples/pages.json", func(d map[string]any) {
			items := make([]any, 16385)
			for i := range items {
				items[i] = "export:" + strconv.Itoa(i)
			}
			first(d, "uses")["items"] = items
		}},
		{"report: unknown verdict", "verify-report/examples/fail.json", func(d map[string]any) { d["verdict"] = "incompatible" }},
		{"report: tier out of range", "verify-report/examples/fail.json", func(d map[string]any) { d["tier"] = 4 }},
		{"report: rule id", "verify-report/examples/fail.json", func(d map[string]any) { first(d, "findings")["rule"] = "surface-missing" }},
		{"report: pass with an error finding", "verify-report/examples/fail.json", func(d map[string]any) {
			d["verdict"] = "pass"
		}},
		{"report: unverified with an error finding", "verify-report/examples/fail.json", func(d map[string]any) {
			d["verdict"] = "unverified"
		}},
		{"report: finding without message", "verify-report/examples/fail.json", func(d map[string]any) { delete(first(d, "findings"), "message") }},
	}
	schemas := map[string]*jsonschema.Schema{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			format := filepath.Dir(c.example)
			format = filepath.Dir(format)
			schema, ok := schemas[format]
			if !ok {
				schema = compile(t, format)
				schemas[format] = schema
			}
			document := load(t, c.example)
			require.NoError(t, schema.Validate(document), "the unmutated example must be valid")
			c.mutate(document)
			require.Error(t, schema.Validate(document))
		})
	}
}
