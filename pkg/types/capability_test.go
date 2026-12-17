package types_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func TestCredentialBackendCapability(t *testing.T) {
	const name = "credential"
	capability, ok := types.ParseCapability(name)
	if !ok || capability != types.CapabilityCredential || !capability.IsBackend() ||
		!slices.Contains(types.AllCapabilities(), capability) || types.CredentialPlugin.ToCapability() != capability {
		t.Fatal("credential missing from the backend capability vocabulary")
	}
	var manifest config.PluginMeta
	if err := manifest.Load(strings.NewReader("id: issuer\ncapabilities: [credential]\n")); err != nil {
		t.Fatal(err)
	}
	if !manifest.HasBackendCapabilities() || manifest.HasUICapabilities() {
		t.Fatal("a credential-only manifest must select a backend process, not a UI")
	}
}

func TestChecksDataCapability(t *testing.T) {
	capability, ok := types.ParseCapability("checks")
	if !ok || capability != types.CapabilityChecks || !slices.Contains(types.AllCapabilities(), capability) {
		t.Fatal("checks missing from the capability vocabulary")
	}
	if !capability.IsData() || capability.IsBackend() {
		t.Fatal("declarative checks must be data-only")
	}

	for _, tc := range []struct {
		capabilities []string
		dataOnly     bool
		backend      bool
		ui           bool
	}{
		{capabilities: []string{"checks"}, dataOnly: true},
		{capabilities: []string{"themes", "checks", "visuals"}, dataOnly: true},
		{capabilities: []string{"resource", "checks"}, backend: true},
		{capabilities: []string{"checks", "ui"}, ui: true},
		{capabilities: []string{"checks", "unknown"}},
	} {
		manifest := config.PluginMeta{Capabilities: tc.capabilities}
		if got := types.HasOnlyDataCapabilities(tc.capabilities); got != tc.dataOnly {
			t.Errorf("HasOnlyDataCapabilities(%q) = %t, want %t", tc.capabilities, got, tc.dataOnly)
		}
		if manifest.HasBackendCapabilities() != tc.backend || manifest.HasUICapabilities() != tc.ui {
			t.Errorf("%q: expected backend=%t, UI=%t", tc.capabilities, tc.backend, tc.ui)
		}
	}
}

func TestManifestAndParserAgreeOnBackendCapabilities(t *testing.T) {
	for _, capability := range types.AllCapabilities() {
		parsed, ok := types.ParseCapability(capability.String())
		manifest := config.PluginMeta{Capabilities: []string{capability.String()}}
		if !ok || parsed != capability || manifest.HasBackendCapabilities() != capability.IsBackend() {
			t.Errorf("manifest and parser disagree on %q", capability)
		}
	}
	const unknown = "credential-future"
	manifest := config.PluginMeta{Capabilities: []string{unknown, "ui"}}
	if _, ok := types.ParseCapability(unknown); ok || manifest.HasBackendCapabilities() {
		t.Fatal("an unknown name must not select a backend process")
	}
}
