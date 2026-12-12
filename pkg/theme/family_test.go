package theme_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/theme"
	"github.com/stretchr/testify/require"
)

const root = `{"id":"night","name":"Night","scheme":"dark","extends":"builtin:void"}`

func family(fields, variants string) string {
	return `{"schema":"omniview.theme/v1","contract":3,"id":"arctic","name":"Arctic",` + fields + `"variants":[` + variants + `]}`
}

func TestDecodeFamilyPreservesDocumentAndInheritance(t *testing.T) {
	const parent = `{"id":"night","name":"Night","scheme":"dark","extends":"builtin:void","colors":{"data-cyan":"{palette.ice}"},"pluginColors":{"example":{"queued":"{palette.ice}"}},"material":"opaque-only","contrast":"high"}`
	const child = `{"id":"dim","name":"Dim","scheme":"dark","extends":"variant:night","colors":{"data-cyan":"#112233"}}`
	data := family(`"palette":{"ice":"#81A1C180"},`, child+","+parent)
	raw := []byte(data)
	decoded, err := theme.ParseFamily("test+owner", raw)
	require.NoError(t, err)
	require.Equal(t, data, string(raw))
	require.Equal(t, "arctic", decoded.ID)
	require.Len(t, decoded.Variants, 2)
	dim, night := decoded.Variants[0], decoded.Variants[1]
	require.Equal(t, "plugin:test%2Bowner/arctic/dim", dim.ID)
	require.Equal(t, map[string]string{"data-cyan": "#112233", "example.queued": "#81A1C180"}, dim.Colors)
	require.Equal(t, "opaque-only", dim.Material)
	require.Empty(t, dim.Contrast)
	require.Equal(t, "high", night.Contrast)
	dim.Colors["example.queued"] = "#334455"
	require.Equal(t, "#81A1C180", night.Colors["example.queued"])
}

func TestDecodeFamilyRejectsInvalidPluginOwner(t *testing.T) {
	for _, owner := range []string{"", "\xff"} {
		_, err := theme.DecodeFamily(owner, strings.NewReader(family("", root)))
		require.ErrorContains(t, err, "nonempty, valid UTF-8 plugin ID")
	}
}

func TestDecodeUserFamilyExternalInheritance(t *testing.T) {
	const parent = `{"id":"night","name":"Night","scheme":"dark","extends":"theme:plugin:my%2Fpack/arctic/night","syntaxStyle":{"syntax-comment":"italic"},"presets":{"shape":"round"},"material":"opaque-only","contrast":"high"}`
	const child = `{"id":"dim","name":"Dim","scheme":"dark","extends":"variant:night","syntaxStyle":{"syntax-comment":"normal"},"presets":{"shape":"default"},"material":"any"}`
	data := []byte(family("", child+","+parent))
	got, err := theme.ParseUserFamily(data)
	require.NoError(t, err)
	require.Equal(t, theme.Family{
		ID: "arctic",
		Variants: []theme.Variant{
			{
				ID: "user:arctic/dim", Name: "Dim", Scheme: "dark", Base: "void",
				Colors: map[string]string{}, ThemeParent: "plugin:my%2Fpack/arctic/night",
				SyntaxStyle: map[string]string{"syntax-comment": "normal"}, Shape: "default", Material: "any",
			},
			{
				ID: "user:arctic/night", Name: "Night", Scheme: "dark", Base: "void",
				Colors: map[string]string{}, ThemeParent: "plugin:my%2Fpack/arctic/night",
				SyntaxStyle: map[string]string{"syntax-comment": "italic"}, Shape: "round", Material: "opaque-only", Contrast: "high",
			},
		},
	}, got)
	_, err = theme.ParseFamily("user", data)
	require.ErrorContains(t, err, "extends must name a built-in theme")

	for _, invalid := range []string{"user:another/night", "plugin:my%2fpack/arctic/night", "plugin:%61rctic/arctic/night"} {
		_, err := theme.ParseUserFamily([]byte(strings.ReplaceAll(string(data), "plugin:my%2Fpack/arctic/night", invalid)))
		require.ErrorContains(t, err, "theme parent must be an exact installed plugin variant ID")
	}
}

func TestDecodeFamilyStrictErrors(t *testing.T) {
	valid := family("", root)
	for _, tc := range []struct{ name, input, want string }{
		{"duplicate built-in role", family("", strings.Replace(root, `"extends":`, `"colors":{"accent":"#112233","\u0061ccent":"#445566"},"extends":`, 1)), "duplicate"},
		{"unknown nested member", family("", strings.Replace(root, `"extends":`, `"presets":{"font":"mono"},"extends":`, 1)), "font"},
		{"unpaired surrogate", strings.Replace(valid, "Arctic", `\uD800`, 1), "surrogate"},
		{"unknown palette key", family("", strings.Replace(root, `"extends":`, `"colors":{"accent":"{palette.missing}"},"extends":`, 1)), "missing"},
		{"unknown variant", strings.Replace(valid, "builtin:void", "variant:absent", 1), "absent"},
		{"inheritance cycle", strings.Replace(valid, "builtin:void", "variant:night", 1), "cycle"},
		{"nullable palette", family(`"palette":null,`, root), "palette"},
		{"unknown contract", strings.Replace(valid, `"contract":3`, `"contract":4`, 1), "contract_unsupported"},
		{"retired contract", strings.Replace(valid, `"contract":3`, `"contract":2`, 1), "must use schema omniview.theme/v1 and contract 3"},
		{"retired purple role", family("", strings.Replace(root, `"extends":`, `"colors":{"chart-purple":"#112233"},"extends":`, 1)), `unknown color role "chart-purple"`},
		{"retired teal role", family("", strings.Replace(root, `"extends":`, `"colors":{"chart-teal":"#112233"},"extends":`, 1)), `unknown color role "chart-teal"`},
		{"trailing document", valid + `{}`, "after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := theme.DecodeFamily("example", strings.NewReader(tc.input))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestDecodeFamilyAllowsOnlyAdditiveRolesToBeAbsentFromCompleteRoot(t *testing.T) {
	raw, err := os.ReadFile("vocabulary.json")
	require.NoError(t, err)
	var vocabulary struct {
		CurrentRoles []string `json:"currentRoles"`
	}
	require.NoError(t, json.Unmarshal(raw, &vocabulary))
	colors := make(map[string]string, len(vocabulary.CurrentRoles))
	for _, role := range vocabulary.CurrentRoles {
		if role != "shadow-color" {
			colors[role] = "#112233"
		}
	}
	document := func() []byte {
		values, err := json.Marshal(colors)
		require.NoError(t, err)
		return []byte(family("", `{"id":"night","name":"Night","scheme":"dark","colors":`+string(values)+`}`))
	}
	decoded, err := theme.ParseFamily("example", document())
	require.NoError(t, err)
	require.True(t, decoded.Variants[0].NoBuiltinBase)

	colors["shadow-color"] = "#66339980"
	decoded, err = theme.ParseFamily("example", document())
	require.NoError(t, err)
	require.Equal(t, "#66339980", decoded.Variants[0].Colors["shadow-color"])

	delete(colors, "accent")
	_, err = theme.ParseFamily("example", document())
	require.ErrorContains(t, err, `missing "accent"`)
}

func TestDecodeFamilyLimits(t *testing.T) {
	valid := family("", root)
	atLimit := valid + strings.Repeat(" ", (256<<10)-len(valid))
	_, err := theme.DecodeFamily("example", strings.NewReader(atLimit))
	require.NoError(t, err)
	oversized := strings.NewReader(atLimit + "  extra unread bytes")
	_, err = theme.DecodeFamily("example", oversized)
	require.ErrorContains(t, err, "262144 bytes")
	require.Positive(t, oversized.Len(), "bound the read before parsing")

	var variants []string
	for i := range 9 {
		variants = append(variants, strings.Replace(root, `"id":"night"`, fmt.Sprintf(`"id":"night-%d"`, i), 1))
	}
	_, err = theme.DecodeFamily("example", strings.NewReader(family("", strings.Join(variants[:8], ","))))
	require.NoError(t, err)
	_, err = theme.DecodeFamily("example", strings.NewReader(family("", strings.Join(variants, ","))))
	require.ErrorContains(t, err, "1 to 8 variants")

	palette := func(n int) string {
		var entries strings.Builder
		entries.WriteString(`"palette":{`)
		for i := range n {
			if i > 0 {
				entries.WriteByte(',')
			}
			fmt.Fprintf(&entries, `"ink-%d":"#112233"`, i)
		}
		entries.WriteString(`},`)
		return entries.String()
	}
	var colors strings.Builder
	colors.WriteString(`,"pluginColors":{"example":{`)
	for i := range 1792 {
		if i > 0 {
			colors.WriteByte(',')
		}
		fmt.Fprintf(&colors, `"role-%d":"#445566"`, i)
	}
	base := strings.TrimSuffix(root, "}") + colors.String() + "}}}"
	_, err = theme.DecodeFamily("example", strings.NewReader(family(palette(256), base)))
	require.NoError(t, err)
	_, err = theme.DecodeFamily("example", strings.NewReader(family(palette(257), root)))
	require.ErrorContains(t, err, "256 entries")
	const child = `{"id":"child","name":"Child","scheme":"dark","extends":"variant:night","pluginColors":{"example":{"role-0":"#778899"}}}`
	_, err = theme.DecodeFamily("example", strings.NewReader(family(palette(256), base+","+child)))
	require.ErrorContains(t, err, "2048 palette and color entries")
}
