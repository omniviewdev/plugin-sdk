package config_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// corpus is the one corpus of manifests: the schema's, which the loader and the
// schema agree on.
const corpus = "../../schema/plugin/testdata"

// answers is what the manifest type says about one file. A file that Load
// refuses has only its sentence: there is no manifest to ask.
type answers struct {
	// load is the exact error of Load, or empty when Load accepts the file.
	load string
	// validate and publish are the errors of Validate and ValidatePublish, or
	// empty for none.
	validate, publish string
	// dataOnly, themeBundle, backend and ui are the four predicates.
	dataOnly, themeBundle, backend, ui bool
}

const (
	missingWebsite     = "plugin.yaml: missing required keys: website"
	missingDescToMaint = "plugin.yaml: missing required keys: description, repository, website, maintainers"
	missingRepoToMaint = "plugin.yaml: missing required keys: repository, website, maintainers"
	missingSiteMaint   = "plugin.yaml: missing required keys: website, maintainers"
)

func refused(sentence string) answers { return answers{load: sentence} }

// manifestTable has one row for every file of the corpus. A new file is a new
// row, written by hand, so the answers of a manifest are a reviewed fact.
//
//nolint:gochecknoglobals,lll // One table, one row per file.
var manifestTable = map[string]answers{
	// What the loader accepts.
	"accept/kubernetes.yaml": {backend: true, ui: true},
	"accept/aws.yaml":        {backend: true, ui: true},

	"accept/sdk-example-resource-plugin.yaml": {publish: missingSiteMaint, backend: true},
	"accept/widgets-full.yaml":                {backend: true, ui: true},
	"accept/scalars.yaml":                     {publish: missingRepoToMaint, backend: true},
	"accept/publish-missing-website.yaml":     {publish: missingWebsite, backend: true},
	"accept/validate-refuses-connection-operation.yaml": {
		validate: `unknown connection operation "frobnicate"`,
		publish:  "plugin.yaml: declaration refused by Validate (at requires.connections)",
		backend:  true,
	},
	"accept/v0.58.0-dev-link.yaml": {publish: missingDescToMaint, backend: true, ui: true},

	"accept/checks-only.yaml":               {dataOnly: true},
	"accept/views-only.yaml":                {dataOnly: true},
	"accept/themes-and-checks.yaml":         {dataOnly: true},
	"accept/themes-and-resource.yaml":       {backend: true},
	"accept/data-only-themes.yaml":          {dataOnly: true, themeBundle: true},
	"accept/theme-bundle-with-visuals.yaml": {dataOnly: true, themeBundle: true},
	"accept/v0.58.0-theme-bundle.yaml":      {dataOnly: true, themeBundle: true},
	"accept/data-only-agent.yaml":           {publish: missingDescToMaint, dataOnly: true},

	// What the schema and the loader both refuse: a retired key, an unknown key, an unknown capability.
	"reject/null-root.yaml":                        refused("plugin.yaml: line 1: plugin manifest must be a mapping (at $)"),
	"reject/retired-components-key.yaml":           refused(`plugin.yaml: line 3: plugin manifest key "components" was removed; contributions are declared by the plugin's UI build (at components)`),
	"reject/retired-dependencies-key.yaml":         refused(`plugin.yaml: line 3: plugin manifest key "dependencies" was removed; declare a connection dependency under requires.connections (at dependencies)`),
	"reject/retired-schema-version-key.yaml":       refused(`plugin.yaml: line 3: plugin manifest key "schema_version" was removed; delete it (at schema_version)`),
	"reject/retired-sdk-protocol-version-key.yaml": refused(`plugin.yaml: line 3: plugin manifest key "sdk_protocol_version" was removed; the SDK sends the protocol it was built with (at sdk_protocol_version)`),
	"reject/retired-theme-key.yaml":                refused(`plugin.yaml: line 3: plugin manifest key "theme" has been renamed to "accent" (at theme)`),
	"reject/tools-capability.yaml":                 refused(`unknown capability "tools"`),
	"reject/unknown-agent-key.yaml":                refused(`plugin.yaml: line 5: unknown key "rules" (at agent.rules)`),
	"reject/unknown-capability.yaml":               refused(`unknown capability "bogus"`),
	"reject/unknown-list-item-key.yaml":            refused(`plugin.yaml: line 5: unknown key "phone" (at maintainers[0].phone)`),
	"reject/unknown-nested-key.yaml":               refused(`plugin.yaml: line 6: unknown key "type" (at requires.connections[0].type)`),
	"reject/unknown-telemetry-key.yaml":            refused(`plugin.yaml: line 5: unknown key "extra" (at telemetry.ui.events[0].extra)`),
	"reject/unknown-top-level-key.yaml":            refused(`plugin.yaml: line 3: unknown key "gadget" (at gadget)`),
	"reject/unknown-views-key.yaml":                refused(`plugin.yaml: line 4: unknown key "packs" (at views.packs)`),

	// What only the loader refuses: a value or a rule that ties two keys together.
	"loader-only/agent-empty-key.yaml":                  refused("agent key must name instructions, prompts or skills"),
	"loader-only/agent-key-without-capability.yaml":     refused("agent capability requires an agent key and the key requires the capability"),
	"loader-only/agent-path-outside-agent-folder.yaml":  refused("agent path must be under agent/"),
	"loader-only/agent-without-key.yaml":                refused("agent capability requires an agent key and the key requires the capability"),
	"loader-only/anchors-and-merges.yaml":               refused("plugin.yaml: line 3: YAML anchors are not allowed (at author)"),
	"loader-only/checks-without-packs.yaml":             refused("checks capability requires non-empty checks.packs"),
	"loader-only/views-without-files.yaml":              refused("views capability requires non-empty views.files"),
	"loader-only/views-key-without-capability.yaml":     refused("views declaration requires the views capability"),
	"loader-only/view-paths-differ-in-case.yaml":        refused("duplicate view file path: two entries differ only in case or not at all"),
	"loader-only/view-path-outside.yaml":                refused("invalid view file path: it is a canonical relative path that ends in .yaml or .yml"),
	"loader-only/data-only-views-with-connections.yaml": refused("data-only views cannot declare requires.connections"),
	"loader-only/data-only-with-connections.yaml":       refused("data-only themes cannot declare requires.connections"),
	"loader-only/duplicate-capability.yaml":             refused(`duplicate capability "resource"`),
	"loader-only/themes-without-families.yaml":          refused("themes capability requires non-empty themes.families"),
	"loader-only/id-capital.yaml":                       refused(idFormSentence),
	"loader-only/id-device-name.yaml":                   refused(idFormSentence),
	"loader-only/id-missing.yaml":                       refused(idFormSentence),
	"loader-only/id-reserved.yaml":                      refused(idReservedSentence),
	"loader-only/id-too-long.yaml":                      refused(idLengthSentence),
	"loader-only/id-underscore.yaml":                    refused(idUnderscoreSentence),
	"loader-only/v0.58.0-zero-value.yaml":               refused(idFormSentence),
}

func corpusFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	require.NoError(t, fs.WalkDir(os.DirFS(corpus), ".", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".yaml") {
			files = append(files, path)
		}
		return err
	}))
	slices.Sort(files)
	return files
}

// Every file of the corpus has a row, and every row has a file, so no manifest
// is in the corpus without its answers written down.
func TestManifestTableCoversTheCorpus(t *testing.T) {
	files := corpusFiles(t)
	var rows []string
	for name := range manifestTable {
		rows = append(rows, name)
	}
	slices.Sort(rows)
	require.Equal(t, files, rows)
}

// What the folder says is what Load does: accept/ loads, the other two do not.
func TestManifestTableFollowsTheFolders(t *testing.T) {
	for name, want := range manifestTable {
		require.Equal(t, strings.HasPrefix(name, "accept/"), want.load == "", name)
	}
}

func TestManifestTable(t *testing.T) {
	for name, want := range manifestTable {
		t.Run(name, func(t *testing.T) {
			manifest, err := os.ReadFile(filepath.Join(corpus, name))
			require.NoError(t, err)
			var meta config.PluginMeta
			err = meta.Load(strings.NewReader(string(manifest)))
			if want.load != "" {
				require.EqualError(t, err, want.load)
				return
			}
			require.NoError(t, err)
			got := answers{
				dataOnly:    meta.IsDataOnly(),
				themeBundle: meta.IsThemeBundle(),
				backend:     meta.HasBackendCapabilities(),
				ui:          meta.HasUICapabilities(),
			}
			if err = meta.Validate(); err != nil {
				got.validate = err.Error()
			}
			if err = meta.ValidatePublish(); err != nil {
				got.publish = err.Error()
			}
			require.Equal(t, want, got)
		})
	}
}

// The two first-party plugins that publish are publishable. The rows must exist
// (a deleted fixture and row must not pass for a zero-valued answer), and the
// files must load, validate and publish.
func TestFirstPartyCopiesArePublishable(t *testing.T) {
	for _, name := range []string{"accept/kubernetes.yaml", "accept/aws.yaml"} {
		row, ok := manifestTable[name]
		require.True(t, ok, "%s must have a row", name)
		require.Empty(t, row.load, name)
		require.Empty(t, row.validate, name)
		require.Empty(t, row.publish, name)

		manifest, err := os.ReadFile(filepath.Join(corpus, name))
		require.NoError(t, err, "%s must be in the corpus", name)
		var meta config.PluginMeta
		require.NoError(t, meta.Load(strings.NewReader(string(manifest))), name)
		require.NoError(t, meta.Validate(), name)
		require.NoError(t, meta.ValidatePublish(), name)
	}
}
