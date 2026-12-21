package config_test

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// The id rule of pkg/ident binds the manifest's id field, so every tool that
// reads a manifest with Load refuses the same ids the host refuses. The
// sentences are the rule's own, written out here so a reworded rule is a
// reviewed edit in two places.
const (
	idFormSentence = "plugin.yaml: id: plugin id must be lower case letters, digits, hyphens and dots, start and end " +
		"with a letter or digit, and have no two dots in a row"
	idLengthSentence     = "plugin.yaml: id: plugin id must be at most 63 bytes"
	idUnderscoreSentence = "plugin.yaml: id: plugin id must not contain an underscore"
	idReservedSentence   = "plugin.yaml: id: plugin id is reserved for the host"
)

func TestLoadRefusesAnIdThatTheIdentRuleRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, id, want string
	}{
		{"empty", "", idFormSentence},
		{"capital", "Acme-Widgets", idFormSentence},
		{"underscore", "acme_widgets", idUnderscoreSentence},
		{"64 bytes", strings.Repeat("a", 64), idLengthSentence},
		{"device name", "nul", idFormSentence},
		{"device name with extension", "com1.acme", idFormSentence},
		{"reserved", "omniview", idReservedSentence},
		{"leading hyphen", "-acme", idFormSentence},
		{"trailing dot", "acme.", idFormSentence},
		{"two dots", "acme..widgets", idFormSentence},
		{"space", "acme widgets", idFormSentence},
		{"path separator", "acme/widgets", idFormSentence},
		{"non-ASCII letter", "acm\u00e9", idFormSentence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := "id: " + strconv.Quote(tc.id) + "\ncapabilities: [resource]\n"
			var meta config.PluginMeta
			err := meta.Load(strings.NewReader(manifest))
			require.EqualError(t, err, tc.want)
			require.Zero(t, meta, "a refused manifest leaves the value alone")
		})
	}
}

func TestLoadRefusesAManifestWithNoId(t *testing.T) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader("capabilities: [resource]\n"))
	require.EqualError(t, err, idFormSentence)
	require.Zero(t, meta)
}

// A reload into a value that holds a manifest starts from that value, but the id
// is the one field it never inherits: a manifest with no id, or a null one, is
// refused, and the receiver stays exactly as it was.
func TestLoadRefusesAReloadWithNoIdAndKeepsTheValue(t *testing.T) {
	for name, manifest := range map[string]string{
		"missing":      "capabilities: [resource]\n",
		"null":         "id: null\ncapabilities: [resource]\n",
		"tilde":        "id: ~\ncapabilities: [resource]\n",
		"no value":     "id:\ncapabilities: [resource]\n",
		"empty string": "id: \"\"\ncapabilities: [resource]\n",
	} {
		t.Run(name, func(t *testing.T) {
			var meta config.PluginMeta
			require.NoError(t, meta.Load(strings.NewReader("id: acme-widgets\nname: Widgets\ncapabilities: [ui]\n")))
			before := meta
			before.Capabilities = slices.Clone(meta.Capabilities)
			require.EqualError(t, meta.Load(strings.NewReader(manifest)), idFormSentence)
			require.Equal(t, before, meta, "a refused reload leaves the receiver as it was")
		})
	}
}

// Every id refusal is a typed error that a caller can map to its own wording,
// and its text stays the rule's sentence. The reserved id also matches
// ErrReservedPluginID.
func TestIdRefusalIsTyped(t *testing.T) {
	for _, tc := range []struct {
		name, id, want string
		reserved       bool
	}{
		{"form", "Acme", idFormSentence, false},
		{"length", strings.Repeat("a", 64), idLengthSentence, false},
		{"underscore", "acme_widgets", idUnderscoreSentence, false},
		{"reserved", "omniview", idReservedSentence, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var meta config.PluginMeta
			err := meta.Load(strings.NewReader("id: " + tc.id + "\ncapabilities: [resource]\n"))
			require.EqualError(t, err, tc.want)
			require.ErrorIs(t, err, config.ErrInvalidPluginID)
			require.Equal(t, tc.reserved, errors.Is(err, config.ErrReservedPluginID))
			require.NotContains(t, err.Error(), tc.id)
		})
	}
	var meta config.PluginMeta
	require.NotErrorIs(t, meta.Load(strings.NewReader("id: acme\nbogus: 1\n")), config.ErrInvalidPluginID)
}

// What SDK v0.58.0 wrote for an empty PluginMeta has no id. The loader reads its
// empty retired keys and refuses the manifest for the id alone.
func TestLoadRefusesTheV058ZeroValueForItsId(t *testing.T) {
	manifest, err := os.ReadFile("../../schema/plugin/testdata/loader-only/v0.58.0-zero-value.yaml")
	require.NoError(t, err)
	var meta config.PluginMeta
	require.EqualError(t, meta.Load(bytes.NewReader(manifest)), idFormSentence)
}

// An id error is the rule's fixed sentence. The id is untrusted text and may
// hold a secret or a control character, so it never reaches the message.
func TestIdErrorNeverHoldsTheId(t *testing.T) {
	for _, id := range []string{
		"Hunter2-Secret-Token",
		"hunter2_secret_token",
		"hunter2\x1b[31m\u202e",
		strings.Repeat("hunter2", 20),
	} {
		var meta config.PluginMeta
		err := meta.Load(strings.NewReader("id: " + strconv.Quote(id) + "\n"))
		require.Error(t, err)
		require.NotContains(t, err.Error(), "hunter2")
		require.NotContains(t, err.Error(), "\x1b")
		require.NotContains(t, err.Error(), "\u202e")
	}
}

// Load refuses what ident refuses and nothing more: every id that passes the
// rule loads, at the limits of its length and form.
func TestLoadAcceptsAnIdThatTheIdentRuleAccepts(t *testing.T) {
	for _, id := range []string{
		"a", "9", "acme-widgets", "acme.widgets", "k8s.io-x", "omniview-widgets", strings.Repeat("a", 63),
	} {
		require.NoError(t, ident.CheckPluginID(id), "the case table must hold valid ids")
		var meta config.PluginMeta
		require.NoError(t, meta.Load(strings.NewReader("id: "+id+"\ncapabilities: [resource]\n")))
		require.Equal(t, id, meta.ID)
	}
}

// The id is checked after the decode and before the data declarations: a
// manifest with two faults reports the id.
func TestLoadChecksTheIdBeforeTheDataDeclarations(t *testing.T) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader("id: Acme\ncapabilities: [themes]\n"))
	require.EqualError(t, err, idFormSentence)
}

// Validate does not repeat the id rule: it checks a value that a caller
// already holds, which Load has admitted or the host has read from JSON.
func TestValidateDoesNotCheckTheId(t *testing.T) {
	require.NoError(t, config.PluginMeta{ID: "Acme_Widgets", Capabilities: []string{"resource"}}.Validate())
}
