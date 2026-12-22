package contractgen

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	credentialprotocol "github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// manifestSchemaPath is the generated schema of plugin.yaml, from the module root.
const manifestSchemaPath = "schema/plugin/v1.json"

// The Native of the surfaces that more than one source reads.
//
//nolint:gosec // Names of surfaces of the table, not credentials.
const (
	nativeResource     = "ResourceWire"
	nativeMetricFinite = "MetricFiniteWire"
	nativeCredential   = "CredentialWire"
)

// Sources are the surfaces whose items the code states: the capability list, the transport traits of the resource and
// credential surfaces, the keys of plugin.yaml, the registered proto descriptors of each proto surface, and the Go
// types that travel as JSON. A surface of the table that no source names has no items: the constant surfaces.
func Sources() []Source {
	sources := []Source{
		{Native: "CapabilitiesMajor", Items: capabilityItems},
		{Native: nativeResource, Items: resourceTraitItems},
		{Native: nativeCredential, Items: credentialTraitItems},
		{Native: "ManifestMajor", Items: manifestKeyItems},
	}
	sources = append(sources, ProtoSources()...)
	return append(sources, WireJSONSources()...)
}

func capabilityItems(fs.FS) ([]string, error) {
	var keys []string
	for _, name := range capability.Names() {
		keys = append(keys, "capability:"+name)
	}
	return keys, nil
}

func resourceTraitItems(fs.FS) ([]string, error) {
	var keys []string
	for _, feature := range resourcev2.KnownFeatures() {
		keys = append(keys, "trait:"+string(feature))
	}
	for _, feature := range resourcev2.NegotiatedFeatures() {
		keys = append(keys, contract.NegotiatedKey("trait:"+string(feature)))
	}
	return keys, nil
}

func credentialTraitItems(fs.FS) ([]string, error) {
	var keys []string
	for _, feature := range credentialprotocol.KnownFeatures() {
		keys = append(keys, "trait:"+string(feature))
	}
	for _, feature := range credentialprotocol.NegotiatedFeatures() {
		keys = append(keys, contract.NegotiatedKey("trait:"+string(feature)))
	}
	return keys, nil
}

// maxSchemaDepth bounds the walk of the schema, which the generator wrote and which has no cycle today.
const maxSchemaDepth = 16

// manifestKeyItems reads every property of schema/plugin/v1.json as a path: a dot between a property and the next, and
// [] after a list. The retired top-level keys that the schema tolerates only in their empty form are not part of the
// contract and are skipped, as config.RetiredKey names them.
func manifestKeyItems(root fs.FS) ([]string, error) {
	data, err := fs.ReadFile(root, manifestSchemaPath)
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if err = json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("%s: %w", manifestSchemaPath, err)
	}
	definitions, _ := document["$defs"].(map[string]any)
	var keys []string
	if err = walkSchema(document, definitions, "", 0, &keys); err != nil {
		return nil, err
	}
	return keys, nil
}

func walkSchema(node map[string]any, definitions map[string]any, at string, depth int, keys *[]string) error {
	if depth > maxSchemaDepth {
		return fmt.Errorf("%s: the schema nests deeper than %d levels at %q", manifestSchemaPath, maxSchemaDepth, at)
	}
	if ref, ok := node["$ref"].(string); ok {
		name, found := strings.CutPrefix(ref, "#/$defs/")
		target, _ := definitions[name].(map[string]any)
		if !found || target == nil {
			return fmt.Errorf("%s: the reference %q is not a definition of the schema", manifestSchemaPath, ref)
		}
		return walkSchema(target, definitions, at, depth+1, keys)
	}
	if properties, ok := node["properties"].(map[string]any); ok {
		if err := walkProperties(properties, definitions, at, depth, keys); err != nil {
			return err
		}
	}
	if items, ok := node["items"].(map[string]any); ok {
		return walkSchema(items, definitions, at+"[]", depth+1, keys)
	}
	return nil
}

// walkProperties adds the path of each property in name order, and walks into it.
func walkProperties(properties map[string]any, definitions map[string]any, at string, depth int, keys *[]string) error {
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if _, retired := config.RetiredKey(name); retired && at == "" {
			continue
		}
		child := name
		if at != "" {
			child = at + "." + name
		}
		*keys = append(*keys, "key:"+child)
		sub, _ := properties[name].(map[string]any)
		if err := walkSchema(sub, definitions, child, depth+1, keys); err != nil {
			return err
		}
	}
	return nil
}
