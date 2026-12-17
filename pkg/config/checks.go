package config

import (
	"encoding/json/jsontext"
	strictJSON "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// ChecksCapability is the manifest capability for declarative check packs.
const ChecksCapability = "checks"

// MaxCheckPacks bounds the number of pack files a plugin may declare.
const MaxCheckPacks = 16

// ChecksSpec lists check pack files relative to the plugin bundle root.
type ChecksSpec struct {
	Packs []string `json:"packs" yaml:"packs"`
}

// UnmarshalYAML rejects unknown fields and YAML's implicit conversion of scalars to strings.
func (s *ChecksSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("checks must contain only a packs list")
	}
	var packs *yaml.Node
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.ShortTag() != "!!str" || key.Value != "packs" {
			return fmt.Errorf("unknown checks field %q: only checks.packs is supported", key.Value)
		}
		if packs != nil {
			return errors.New("duplicate checks.packs declaration")
		}
		packs = node.Content[i+1]
	}
	if packs == nil {
		s.Packs = nil
		return nil
	}
	if !yamlStringList(packs) {
		return errors.New("checks.packs must be a list of paths")
	}
	return packs.Decode(&s.Packs)
}

// A value field sees explicit nulls and repeated keys that decoding straight
// into PluginMeta.Checks would otherwise discard or merge.
type checksJSONField struct {
	value *ChecksSpec
}

func (f *checksJSONField) UnmarshalJSON(data []byte) error {
	if f.value != nil {
		return errors.New("duplicate checks declaration")
	}
	f.value = new(ChecksSpec)
	return f.value.UnmarshalJSON(data)
}

// UnmarshalJSON accepts only the exact packs field. JSON null is not a list
// or a path, even though the standard decoder accepts it for both types.
func (s *ChecksSpec) UnmarshalJSON(data []byte) error {
	type plain ChecksSpec
	var next plain
	nonNull := strictJSON.UnmarshalFromFunc(func(dec *jsontext.Decoder, _ any) error {
		if dec.PeekKind() == 'n' {
			return errors.New("checks declarations must not be null")
		}
		return errors.ErrUnsupported
	})
	if err := strictJSON.Unmarshal(data, &next, strictJSON.RejectUnknownMembers(true),
		strictJSON.WithUnmarshalers(nonNull)); err != nil {
		return fmt.Errorf("checks: %w", err)
	}
	*s = ChecksSpec(next)
	return nil
}

func (s *ChecksSpec) validate(hasCapability bool) error {
	if !hasCapability {
		if s != nil {
			return errors.New("checks declaration requires the checks capability")
		}
		return nil
	}
	if s == nil || len(s.Packs) == 0 {
		return errors.New("checks capability requires non-empty checks.packs")
	}
	if len(s.Packs) > MaxCheckPacks {
		return fmt.Errorf("checks.packs must contain 1 to %d files", MaxCheckPacks)
	}
	for i, path := range s.Packs {
		if !ValidCheckPackPath(path) {
			return fmt.Errorf("invalid check pack path %q", path)
		}
		if slices.Contains(s.Packs[:i], path) {
			return fmt.Errorf("duplicate check pack path %q", path)
		}
	}
	return nil
}

// ValidCheckPackPath checks a canonical slash-separated bundle path without
// reading the filesystem. Callers must also confine file opens to the bundle.
func ValidCheckPackPath(path string) bool {
	if !fs.ValidPath(path) || strings.ContainsAny(path, `\:`) || strings.ContainsFunc(path, unicode.IsControl) {
		return false
	}
	// Reject the root itself and components that would change under Windows
	// path normalization, even when validating a bundle on another platform.
	for part := range strings.SplitSeq(path, "/") {
		if strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") {
			return false
		}
	}
	return true
}
