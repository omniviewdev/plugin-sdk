package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// Key paths that [PluginMeta.ValidatePublish] reports for a declaration that
// Validate refuses, and a key it names as missing.
const (
	pathCapabilities        = "capabilities"
	pathExportsConnections  = "exports.connections"
	pathRequiresConnections = "requires.connections"
)

// IsThemeBundle reports whether the plugin declares themes and nothing but
// themes or visuals. It is a rule about theme files, which a bundle of this
// shape reads and extracts under strict member rules, and not about whether a
// plugin has a process or a UI: that is [PluginMeta.IsDataOnly]. A plugin that
// declares themes beside check packs is not a theme bundle, so its check packs
// are never refused as unknown theme members.
func (m PluginMeta) IsThemeBundle() bool {
	return m.DeclaresThemes() && !slices.ContainsFunc(m.Capabilities, func(name string) bool {
		return name != string(capability.Themes) && name != string(capability.Visuals)
	})
}

// ValidatePublish checks that the manifest may be published to the registry. It
// is an author-side check: a host loads a manifest that [PluginMeta.Load]
// accepts whether or not it passes here.
//
// It runs [PluginMeta.Validate] first. A manifest must then name an id and a
// version, and, unless it is a [PluginMeta.IsThemeBundle], a name, a
// description, a repository, a website, at least one maintainer and at least one
// capability. One error names every missing key, in that order; it holds key
// names and no value. A manifest that Validate refuses gets one sentence with
// the key path of the refusal and no text of Validate's, which can quote a
// manifest value; call Validate for the rule.
func (m PluginMeta) ValidatePublish() error {
	if path, err := m.validateAt(); err != nil {
		return fmt.Errorf("plugin.yaml: declaration refused by Validate (at %s)", path)
	}
	var missing []string
	if strings.TrimSpace(m.ID) == "" {
		missing = append(missing, "id")
	}
	if strings.TrimSpace(m.Version) == "" {
		missing = append(missing, "version")
	}
	// A bundle of themes and visuals needs no code plugin catalog metadata.
	if !m.IsThemeBundle() {
		for _, required := range []struct {
			key     string
			present bool
		}{
			{"name", m.Name != ""},
			{"description", m.Description != ""},
			{"repository", m.Repository != ""},
			{"website", m.Website != ""},
			{"maintainers", len(m.Maintainers) > 0},
			{pathCapabilities, len(m.Capabilities) > 0},
		} {
			if !required.present {
				missing = append(missing, required.key)
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("plugin.yaml: missing required keys: %s", strings.Join(missing, ", "))
	}
	return nil
}
