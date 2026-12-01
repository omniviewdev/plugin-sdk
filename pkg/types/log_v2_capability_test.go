package types_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// The log contract v2 is registered under the key "log.v2": a host that parses the capabilities of
// a plugin must know it, or it drops the capability and never starts a controller for it.
func TestLogV2IsABackendCapability(t *testing.T) {
	const name = "log.v2"
	capability, ok := types.ParseCapability(name)
	if !ok || capability.String() != name || !capability.IsBackend() || !slices.Contains(types.AllCapabilities(), capability) {
		t.Fatalf("log.v2 is missing from the backend capability vocabulary: %q %v", capability, ok)
	}
	var manifest config.PluginMeta
	if err := manifest.Load(strings.NewReader("id: logger\ncapabilities: [log.v2]\n")); err != nil {
		t.Fatal(err)
	}
	if !manifest.HasBackendCapabilities() || manifest.HasUICapabilities() {
		t.Fatal("a manifest whose only capability is log.v2 must select a backend process")
	}
}
