package contract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// factsDocument is a facts file as a map, so a test can leave a member out or set it to null.
func factsDocument() map[string]any {
	return map[string]any{
		"format": contract.FactsFormat,
		"plugin": map[string]any{"id": "kubernetes", "version": "0.21.2"},
		"built": map[string]any{
			"sdk": "v0.58.0", "sdkIndex": "sha256:" + strings.Repeat("ab", 32), "go": "go1.24.0",
		},
		"manifestDigest": "sha256:" + strings.Repeat("cd", 32),
		"binaries":       []any{map[string]any{"os": "darwin", "arch": "arm64", "sha256": strings.Repeat("ef", 32)}},
		"uses": []any{map[string]any{
			"surface": "sdk/resource@5", "required": 1, "items": []any{"trait:actionAccess"},
		}},
		"offers": []any{map[string]any{"surface": "kubernetes/links@1", "revision": 2}},
	}
}

// ParseFacts reads a facts file as the index is read: exact member names, none twice, one value, every required
// member there and none null, the document under the cap, and no message that holds a byte of it.
func TestParseFactsIsStrict(t *testing.T) {
	facts, parseErr := contract.ParseFacts(marshal(t, factsDocument()))
	require.NoError(t, parseErr)
	require.Equal(t, "kubernetes", facts.Plugin.ID)
	require.Equal(t, "sdk/resource@5", facts.Uses[0].Surface)
	require.Equal(t, []string{"trait:actionAccess"}, facts.Uses[0].Items)

	for _, path := range [][]string{
		{"format"}, {"plugin"}, {"plugin", "id"}, {"plugin", "version"}, {"uses"}, {"uses", "0", "surface"},
		{"uses", "0", "required"}, {"uses", "0", "items"}, {"offers", "0", "surface"}, {"offers", "0", "revision"},
		{"binaries", "0", "os"}, {"binaries", "0", "arch"}, {"binaries", "0", "sha256"},
	} {
		name := strings.Join(path, ".")
		t.Run("without "+name, func(t *testing.T) {
			_, err := contract.ParseFacts(marshal(t, without(t, factsDocument(), path...)))
			require.ErrorIs(t, err, contract.ErrUnreadable)
		})
		t.Run("null "+name, func(t *testing.T) {
			_, err := contract.ParseFacts(marshal(t, nulled(t, factsDocument(), path...)))
			require.ErrorIs(t, err, contract.ErrUnreadable)
		})
	}
	// The optional members may be left out and may not be null.
	for _, path := range [][]string{{"built"}, {"manifestDigest"}, {"binaries"}, {"offers"}, {"built", "sdk"}} {
		_, err := contract.ParseFacts(marshal(t, without(t, factsDocument(), path...)))
		require.NoError(t, err, strings.Join(path, "."))
		_, err = contract.ParseFacts(marshal(t, nulled(t, factsDocument(), path...)))
		require.ErrorIs(t, err, contract.ErrUnreadable, strings.Join(path, "."))
	}

	for name, document := range map[string][]byte{
		"an unknown member":  []byte(`{"format":"omniview.plugin-facts/v1","secret-token-123":1}`),
		"a member in a case": []byte(strings.Replace(string(marshal(t, factsDocument())), `"plugin"`, `"Plugin"`, 1)),
		"two values":         append(marshal(t, factsDocument()), marshal(t, factsDocument())...),
		"not json":           []byte("secret-token-123"),
		"empty":              nil,
	} {
		_, err := contract.ParseFacts(document)
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), "secret-token-123", name)
	}
	_, tooLarge := contract.ParseFacts(append([]byte(`{"format":"x"}`), make([]byte, contract.MaxIndexBytes)...))
	require.ErrorIs(t, tooLarge, contract.ErrIndexTooLarge)
}

// The values of a facts file are checked before anything uses them: names, digests and counts, and every message is
// fixed text.
func TestValidateFactsRefusesWhatTheSchemaAndTheBoundsRefuse(t *testing.T) {
	base := func() contract.Facts {
		facts, err := contract.ParseFacts(marshal(t, factsDocument()))
		require.NoError(t, err)
		return facts
	}
	require.NoError(t, contract.ValidateFacts(base()))

	tooMany := make([]contract.Use, contract.MaxSurfaces+1)
	for i := range tooMany {
		id := "sdk/s" + strings.Repeat("a", i%9) + "@" + strings.Repeat("1", 1+i/9)
		tooMany[i] = contract.Use{Surface: id, Items: []string{}}
	}
	items := make([]string, contract.MaxFactItems+1)
	for i := range items {
		items[i] = "rpc:x." + strings.Repeat("a", i%50) + strings.Repeat("b", i/50+1)
	}

	for name, mutate := range map[string]func(*contract.Facts){
		"another format":            func(f *contract.Facts) { f.Format = "omniview.plugin-facts/v2" },
		"an id in capitals":         func(f *contract.Facts) { f.Plugin.ID = "Kubernetes" },
		"an id with a line break":   func(f *contract.Facts) { f.Plugin.ID = "kube\nrnetes" },
		"an id of 64 bytes":         func(f *contract.Facts) { f.Plugin.ID = strings.Repeat("a", 64) },
		"an empty id":               func(f *contract.Facts) { f.Plugin.ID = "" },
		"a version with a control":  func(f *contract.Facts) { f.Plugin.Version = "1\x1b[31m" },
		"an empty version":          func(f *contract.Facts) { f.Plugin.Version = "" },
		"a long version":            func(f *contract.Facts) { f.Plugin.Version = strings.Repeat("1", 200) },
		"a surface that is not one": func(f *contract.Facts) { f.Uses[0].Surface = "secret-token-123" },
		"a surface in capitals":     func(f *contract.Facts) { f.Uses[0].Surface = "SDK/resource@5" },
		"a surface used twice":      func(f *contract.Facts) { f.Uses = append(f.Uses, f.Uses[0]) },
		"a revision below zero":     func(f *contract.Facts) { f.Uses[0].Required = -1 },
		"a revision past the bound": func(f *contract.Facts) { f.Uses[0].Required = 1 << 40 },
		"an item that is not one":   func(f *contract.Facts) { f.Uses[0].Items = []string{"no kind"} },
		"an item with a bidi mark":  func(f *contract.Facts) { f.Uses[0].Items = []string{"rpc:a\u202eb"} },
		"an item twice":             func(f *contract.Facts) { f.Uses[0].Items = []string{"rpc:a", "rpc:a"} },
		"a key of the reserved negotiated kind": func(f *contract.Facts) {
			f.Uses[0].Items = []string{"negotiated:trait:actionAccess"}
		},
		"a negotiated key that is no marker": func(f *contract.Facts) { f.Uses[0].Items = []string{"negotiated:x"} },
		"a digest in capitals": func(f *contract.Facts) {
			f.Built.SDKIndex = "sha256:" + strings.Repeat("AB", 32)
		},
		"a digest that is short":    func(f *contract.Facts) { f.ManifestDigest = "sha256:abc" },
		"an sdk that is not one":    func(f *contract.Facts) { f.Built.SDK = "0.58.0" },
		"a go that is not one":      func(f *contract.Facts) { f.Built.Go = "1.24" },
		"a binary os in capitals":   func(f *contract.Facts) { f.Binaries[0].OS = "Darwin" },
		"a binary hash that is bad": func(f *contract.Facts) { f.Binaries[0].SHA256 = "secret-token-123" },
		"an offer that is not one":  func(f *contract.Facts) { f.Offers[0].Surface = "x" },
		"an offer twice":            func(f *contract.Facts) { f.Offers = append(f.Offers, f.Offers[0]) },
		"an offer past the bound":   func(f *contract.Facts) { f.Offers[0].Revision = 1 << 40 },
		"too many surfaces":         func(f *contract.Facts) { f.Uses = tooMany },
		"too many items":            func(f *contract.Facts) { f.Uses[0].Items = items },
	} {
		t.Run(name, func(t *testing.T) {
			facts := base()
			mutate(&facts)
			err := contract.ValidateFacts(facts)
			require.ErrorIs(t, err, contract.ErrInvalid)
			require.NotContains(t, err.Error(), "secret-token-123")
			require.NotContains(t, err.Error(), "\x1b")
		})
	}

	// A development SDK, a plugin with no binary, and a plugin that offers nothing are facts too.
	dev := base()
	dev.Built = &contract.Built{SDK: "(devel)"}
	dev.Binaries, dev.Offers = nil, nil
	require.NoError(t, contract.ValidateFacts(dev))
	dataOnly := contract.Facts{Format: contract.FactsFormat, Plugin: contract.Plugin{ID: "theme-pack", Version: "1.0.0"}}
	dataOnly.Uses = []contract.Use{}
	require.NoError(t, contract.ValidateFacts(dataOnly))
}

// A facts file round-trips through its own encoder: what a build writes is what Check reads.
func TestFactsRoundTrip(t *testing.T) {
	facts, err := contract.ParseFacts(marshal(t, factsDocument()))
	require.NoError(t, err)
	data, err := json.Marshal(facts)
	require.NoError(t, err)
	again, err := contract.ParseFacts(data)
	require.NoError(t, err)
	require.Equal(t, facts, again)
}
