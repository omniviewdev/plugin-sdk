// Package templates_test holds the checks of templates/ that are the SDK's own, and so stay out of an author's copy.
// Those that need Node are in `hack/templates-check.sh`.
package templates_test

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const uiTemplate = "../../templates/ui/"

func TestTheUIManifestLoads(t *testing.T) {
	file, err := os.Open(uiTemplate + "plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var meta config.PluginMeta
	if err = meta.Load(file); err != nil {
		t.Fatal(err)
	}
	if err = meta.Validate(); err != nil {
		t.Fatal(err)
	}
	// The strings that an author replaces.
	if meta.ID != "template-ui" || meta.Name != "Template UI" || !slices.Equal(meta.Capabilities, []string{"ui"}) {
		t.Fatalf("id %q, name %q, capabilities %v", meta.ID, meta.Name, meta.Capabilities)
	}
}

// One exact version: no range, no dist-tag, no path. The three packages are released together.
func TestTheUITemplatePinsTheOmniviewPackagesToOneVersion(t *testing.T) {
	data, err := os.ReadFile(uiTemplate + "ui/package.json")
	if err != nil {
		t.Fatal(err)
	}
	// Read by name, not into tagged fields: a field tagged `dependencies` reads as the manifest key the SDK retired.
	var manifest map[string]any
	if err = json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	pinned := func(group, name string) string {
		packages, _ := manifest[group].(map[string]any)
		version, _ := packages[name].(string)
		return version
	}
	runtime := pinned("dependencies", "@omniviewdev/runtime")
	if !regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`).MatchString(runtime) {
		t.Fatalf("@omniviewdev/runtime is %q, not an exact version", runtime)
	}
	for name, got := range map[string]string{
		"@omniviewdev/kit":         pinned("dependencies", "@omniviewdev/kit"),
		"@omniviewdev/vite-plugin": pinned("devDependencies", "@omniviewdev/vite-plugin"),
	} {
		if got != runtime {
			t.Errorf("%s is %q and @omniviewdev/runtime is %q", name, got, runtime)
		}
	}
}
