// Package decodeviolation holds the decodes that TestOnlyLoadDecodesPluginMeta
// must find, and the ones it must leave alone. It is not part of the SDK: go
// ignores a testdata directory, and the test loads it by its path.
package decodeviolation

import (
	"encoding/json"
	"io"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// derived is a defined type with PluginMeta's fields, so a decode into it
// fills a manifest that Load never checked.
type derived config.PluginMeta

// Alias is another name for PluginMeta.
type Alias = config.PluginMeta

// Embedding holds a manifest by embedding it.
type Embedding struct {
	config.PluginMeta
	Extra string
}

// Info holds a manifest in a field. A package that decodes into Info needs no
// import of pkg/config.
type Info struct {
	Name     string
	Metadata config.PluginMeta
}

// holder carries a manifest among other fields.
type holder struct {
	Name   string
	Plugin config.PluginMeta
}

var initMeta config.PluginMeta

// initErr decodes at package initialisation, outside any function.
var initErr = yaml.Unmarshal([]byte("id: acme"), &initMeta)

func YAMLUnmarshal(data []byte) error {
	var meta config.PluginMeta
	return yaml.Unmarshal(data, &meta)
}

func YAMLDecoder(reader io.Reader) error {
	meta := &config.PluginMeta{}
	return yaml.NewDecoder(reader).Decode(meta)
}

func YAMLNode(node *yaml.Node) error {
	var meta config.PluginMeta
	return node.Decode(&meta)
}

func JSONUnmarshal(data []byte) error {
	var meta config.PluginMeta
	return json.Unmarshal(data, &meta)
}

func JSONDecoder(reader io.Reader) error {
	var metas []config.PluginMeta
	return json.NewDecoder(reader).Decode(&metas)
}

func DerivedType(data []byte) error {
	var meta derived
	return yaml.Unmarshal(data, &meta)
}

func AliasType(data []byte) error {
	var meta Alias
	return yaml.Unmarshal(data, &meta)
}

func EmbeddingStruct(data []byte) error {
	var value Embedding
	return json.Unmarshal(data, &value)
}

func InsideAStruct(data []byte) error {
	var value holder
	return json.Unmarshal(data, &value)
}

func InsideAMap(data []byte) error {
	var value map[string]*config.PluginMeta
	return yaml.Unmarshal(data, &value)
}

// decodeInto decodes into a type that its caller picks.
func decodeInto[T any](data []byte, into *T) error {
	return yaml.Unmarshal(data, into)
}

func GenericHelperWithExplicitType(data []byte) error {
	var meta config.PluginMeta
	return decodeInto[config.PluginMeta](data, &meta)
}

func GenericHelperWithInferredType(data []byte) error {
	var info Info
	return decodeInto(data, &info)
}

// The functions below decode other values and must not be reported.

func OtherStruct(data []byte) error {
	var value struct{ ID string }
	return yaml.Unmarshal(data, &value)
}

func Untyped(data []byte) error {
	var value any
	return json.Unmarshal(data, &value)
}

func GenericHelperWithAnotherType(data []byte) error {
	var value struct{ ID string }
	return decodeInto(data, &value)
}

func LoadIsTheDecoder(reader io.Reader) error {
	var meta config.PluginMeta
	return meta.Load(reader)
}
