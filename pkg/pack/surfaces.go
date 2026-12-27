package pack

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// UsesInput is what the SDK rows of a plugin's facts are made from.
type UsesInput struct {
	// Index is the index of the SDK the plugin was built with.
	Index contract.Index
	// Binary is whether the archive holds a binary.
	Binary bool
	// Described are the capabilities that the binary says it serves, and Traits the resource traits.
	Described []string
	Traits    []string
	// Manifest is plugin.yaml as it is packed.
	Manifest []byte
}

// capabilitySurfaces are the surfaces, by name without a major, that serving a capability uses. The majors are the
// index's.
func capabilitySurfaces(name capability.Capability) []string {
	switch name {
	case capability.Resource:
		return []string{"sdk/resource"}
	case capability.Exec:
		return []string{"sdk/exec-session"}
	case capability.Log:
		return []string{"sdk/logs@1", "sdk/logs-session"}
	case capability.LogV2:
		return []string{"sdk/logs@2"}
	case capability.Metric:
		return []string{"sdk/metric-session", "sdk/metric-finite"}
	case capability.Networker:
		return []string{"sdk/networker-session"}
	case capability.Credential:
		return []string{"sdk/credential"}
	case capability.Settings:
		return []string{"sdk/settings"}
	case capability.Signals:
		return []string{"sdk/signals"}
	case capability.UI, capability.Visuals, capability.Themes, capability.Checks, capability.Agent, capability.Views:
	}
	return nil
}

// SDKUses are the SDK rows of a plugin's facts, in the order of their surfaces. A manifest key that the index does not
// have is left out; a capability or a trait that it does not have is an error, since the plugin serves what its own
// index cannot name.
func SDKUses(in UsesInput) ([]contract.Use, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(in.Manifest, &document); err != nil || len(document.Content) != 1 {
		return nil, errors.New("pack: the manifest is not one YAML document")
	}
	root := document.Content[0]
	var declared []string
	for _, node := range member(root, "capabilities").Content {
		declared = append(declared, "capability:"+node.Value)
	}
	var keys []string
	manifestKeys(root, "", &keys)

	wanted := map[string][]string{"sdk/capabilities": declared, "sdk/manifest": keys}
	if slices.Contains(declared, "capability:"+string(capability.Themes)) {
		wanted["sdk/theme"] = nil
	}
	if in.Binary {
		for _, name := range []string{"sdk/handshake", "sdk/plugin-info", "sdk/rpcmeta"} {
			wanted[name] = nil
		}
	}
	for _, name := range in.Described {
		for _, surface := range capabilitySurfaces(capability.Capability(name)) {
			wanted[surface] = nil
		}
	}
	if len(in.Traits) > 0 {
		for _, trait := range in.Traits {
			wanted["sdk/resource"] = append(wanted["sdk/resource"], "trait:"+trait)
		}
	}
	uses := make([]contract.Use, 0, len(wanted))
	for name, items := range wanted {
		use, err := useOf(in.Index, name, items)
		if err != nil {
			return nil, err
		}
		uses = append(uses, use)
	}
	slices.SortFunc(uses, func(a, b contract.Use) int { return strings.Compare(a.Surface, b.Surface) })
	return uses, nil
}

// useOf is the one maker of a use: the surface of the index named name, at its one major or the major name says, the
// items it lists, and the highest revision that introduced one of them.
func useOf(index contract.Index, name string, items []string) (contract.Use, error) {
	for _, surface := range index.Surfaces {
		bare, _, _ := strings.Cut(surface.ID, "@")
		if surface.ID != name && bare != name {
			continue
		}
		since := make(map[string]int, len(surface.Items))
		for _, item := range surface.Items {
			since[item.Key] = item.Since
		}
		use := contract.Use{Surface: surface.ID, Required: 0, Items: []string{}, Digest: ""}
		for _, key := range items {
			introduced, held := since[key]
			switch {
			case held:
				// A feature that is announced before it is stated is lost on a build without it, and the plugin
				// loads: the plugin does not require it. Only this file can tell a build that was released before
				// the feature was made.
				if _, negotiated := since[contract.NegotiatedKey(key)]; negotiated {
					continue
				}
				use.Items = append(use.Items, key)
				use.Required = max(use.Required, introduced)
			case !strings.HasPrefix(key, "key:"):
				return contract.Use{}, fmt.Errorf("pack: the SDK index has no %q in %s", key, surface.ID)
			}
		}
		slices.Sort(use.Items)
		use.Items = slices.Compact(use.Items)
		return use, nil
	}
	return contract.Use{}, fmt.Errorf("pack: the SDK index has no surface %s", name)
}

// manifestKeys adds the key of each member of a manifest, spelled as the index spells them: a dot between the names of
// nested members and [] after the name of a list.
func manifestKeys(node *yaml.Node, at string, keys *[]string) {
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			child := node.Content[i].Value
			if at != "" {
				child = at + "." + child
			}
			*keys = append(*keys, "key:"+child)
			manifestKeys(node.Content[i+1], child, keys)
		}
	case yaml.SequenceNode:
		for _, element := range node.Content {
			manifestKeys(element, at+"[]", keys)
		}
	case yaml.DocumentNode, yaml.ScalarNode, yaml.AliasNode:
	}
}
