package config

import (
	"encoding/json/jsontext"
	strictJSON "encoding/json/v2"
	"errors"
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxViewFiles is the most view files a plugin may declare.
const MaxViewFiles = 16

// ViewsSpec lists view files relative to the plugin bundle root.
type ViewsSpec struct {
	Files []string `json:"files" yaml:"files"`
}

// UnmarshalYAML rejects unknown fields and YAML's implicit conversion of scalars to strings.
func (s *ViewsSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errViewsShape
	}
	var files *yaml.Node
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.ShortTag() != yamlStrTag || key.Value != "files" {
			return fmt.Errorf("unknown views field %q: only views.files is supported", key.Value)
		}
		if files != nil {
			return errors.New("duplicate views.files declaration")
		}
		files = node.Content[i+1]
	}
	if files == nil {
		s.Files = nil
		return nil
	}
	if !yamlStringList(files) {
		return errors.New("views.files must be a list of paths")
	}
	return files.Decode(&s.Files)
}

var errViewsShape = errors.New("views must contain only a files list")

// A value field sees explicit nulls and repeated keys that decoding straight
// into PluginMeta.Views would otherwise discard or merge.
type viewsJSONField struct {
	value *ViewsSpec
}

func (f *viewsJSONField) UnmarshalJSON(data []byte) error {
	if f.value != nil {
		return errors.New("duplicate views declaration")
	}
	f.value = new(ViewsSpec)
	return f.value.UnmarshalJSON(data)
}

// UnmarshalJSON accepts only the exact files field. JSON null is not a list
// or a path, even though the standard decoder accepts it for both types.
func (s *ViewsSpec) UnmarshalJSON(data []byte) error {
	type plain ViewsSpec
	var next plain
	nonNull := strictJSON.UnmarshalFromFunc(func(dec *jsontext.Decoder, _ any) error {
		if dec.PeekKind() == 'n' {
			return errors.New("views declarations must not be null")
		}
		return errors.ErrUnsupported
	})
	if err := strictJSON.Unmarshal(data, &next, strictJSON.RejectUnknownMembers(true),
		strictJSON.WithUnmarshalers(nonNull)); err != nil {
		return fmt.Errorf("views: %w", err)
	}
	*s = ViewsSpec(next)
	return nil
}

func (s *ViewsSpec) validate(hasCapability bool) error {
	if !hasCapability {
		if s != nil {
			return errors.New("views declaration requires the views capability")
		}
		return nil
	}
	if s == nil || len(s.Files) == 0 {
		return errors.New("views capability requires non-empty views.files")
	}
	if len(s.Files) > MaxViewFiles {
		return fmt.Errorf("views.files must contain 1 to %d files", MaxViewFiles)
	}
	// Two names that differ in case alone are one file on some disks and two on others.
	seen := make(map[string]struct{}, len(s.Files))
	for _, file := range s.Files {
		if ext := path.Ext(file); !ValidCheckPackPath(file) || ext != ".yaml" && ext != ".yml" {
			return errors.New("invalid view file path: it is a canonical relative path that ends in .yaml or .yml")
		}
		folded := strings.ToLower(file)
		if _, dup := seen[folded]; dup {
			return errors.New("duplicate view file path: two entries differ only in case or not at all")
		}
		seen[folded] = struct{}{}
	}
	return nil
}
