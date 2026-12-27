// The checks of this template that need no Node. `hack/templates-check.sh` installs, type-checks, tests and builds it.
package ui_test

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

func TestTheManifestLoads(t *testing.T) {
	file, err := os.Open("plugin.yaml")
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
func TestTheOmniviewPackagesArePinnedToOneVersion(t *testing.T) {
	data, err := os.ReadFile("ui/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err = json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	exact := regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)
	runtime := manifest.Dependencies["@omniviewdev/runtime"]
	if !exact.MatchString(runtime) {
		t.Fatalf("@omniviewdev/runtime is %q, not an exact version", runtime)
	}
	for name, got := range map[string]string{
		"@omniviewdev/kit":         manifest.Dependencies["@omniviewdev/kit"],
		"@omniviewdev/vite-plugin": manifest.DevDependencies["@omniviewdev/vite-plugin"],
	} {
		if got != runtime {
			t.Errorf("%s is %q and @omniviewdev/runtime is %q", name, got, runtime)
		}
	}
}
