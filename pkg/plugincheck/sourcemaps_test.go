package plugincheck_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

// A plugin that publishes its source on purpose builds maps, and the archive of the check holds them as pack's does.
func TestABuildWithSourceMapsIsPackedOnlyWhenAsked(t *testing.T) {
	// The build writes a real map beside its script, and lists both.
	fake(t, "pnpm", `[ "$*" != "run build" ] || { mkdir -p dist && cp -R ../built/. dist/; }`)
	plugin := uiFiles(files(), `"build": "vite build"`)
	plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, ui]", 1)
	facts := contract.UIFacts{
		Format: contract.UIFactsFormat, PluginID: "notes", Built: contract.UIBuilt{Kit: "1.0.0"},
		Uses: []contract.Use{},
	}
	for name, body := range map[string]string{
		"assets/views.js":     "export {};\n",
		"assets/views.js.map": `{"version":3,"sources":["views.ts"],"sourcesContent":["secret"],"mappings":""}`,
	} {
		plugin["built/"+name] = body
		sum := sha256.Sum256([]byte(body))
		facts.Files = append(facts.Files, contract.UIFile{Path: name, SHA256: hex.EncodeToString(sum[:])})
	}
	data, err := json.Marshal(facts)
	require.NoError(t, err)
	plugin["built/ui-facts.json"] = string(data)
	dir := write(t, plugin)

	report := check(t, plugincheck.Options{Dir: dir})
	require.Equal(t, plugincheck.StateFailed, stage(t, report, plugincheck.StageArchive).State, report.Findings)
	require.Contains(t, rules(report), "error archive.failed", report.Findings)

	report = check(t, plugincheck.Options{Dir: dir, SourceMaps: true})
	require.Equal(t, plugincheck.StatePassed, stage(t, report, plugincheck.StageArchive).State, report.Findings)
	require.Zero(t, report.Errors(), report.Findings)
}
