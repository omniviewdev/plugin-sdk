package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/theme"
)

func requireInterchangeNode(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node.js is required for the local kit compiler")
	}
}

func runInterchange(t *testing.T, args ...string) (int, []byte, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := Run(t.Context(), args, &stdout, &stderr)
	return status, stdout.Bytes(), stderr.String()
}

func interchangeFixture(t *testing.T, path string, contents []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), path)
	if err := os.WriteFile(name, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func interchangeRead(t *testing.T, path string) []byte {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}

func TestDTCGRoundTripAllBuiltins(t *testing.T) {
	t.Parallel()
	requireInterchangeNode(t)
	ids := []string{"void", "dark", "light", "obsidian", "carbon", "solarized-dark", "solarized-light", "high-contrast-dark", "high-contrast-light"}
	builtins, err := runCompiler(t.Context(), compilerRequest{Builtins: ids})
	require.NoError(t, err)
	expected := make(map[string]CompiledVariant, len(ids))
	for _, variant := range builtins.Variants {
		expected[variant.ID] = variant
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, expected, id)
			want := expected[id]
			status, tokens, report := runInterchange(t, "export", "--format", "dtcg", id)
			require.Zero(t, status, "%s", report)
			if id == "void" {
				checkExportedAlpha(t, tokens)
			}
			input := interchangeFixture(t, id+".tokens.json", tokens)
			status, family, report := runInterchange(t, "import", input)
			require.Zero(t, status, "%s", report)
			decoded, parseErr := theme.ParseFamily("interchange-test", family)
			require.NoError(t, parseErr)
			got := decoded.Variants[0]
			require.Equal(t, want.Colors, got.Colors)
			require.Equal(t, want.Scheme, got.Scheme)
			require.Equal(t, want.Contrast, got.Contrast)
			roundTrip := interchangeFixture(t, id+".theme.json", family)
			lintStatus, findings, diagnostics := runInterchange(t, "lint", roundTrip)
			require.Zero(t, lintStatus, "round-tripped %s failed strict contrast:\n%s\n%s", id, findings, diagnostics)
		})
	}
}

func checkExportedAlpha(t *testing.T, tokens []byte) {
	t.Helper()
	var doc struct {
		Color struct {
			Type  string `json:"$type"`
			Hover struct {
				Value struct {
					Space      string     `json:"colorSpace"`
					Components [3]float64 `json:"components"`
					Alpha      float64    `json:"alpha"`
					Hex        string     `json:"hex"`
				} `json:"$value"`
			} `json:"hover-row"`
		} `json:"color"`
	}
	if err := json.Unmarshal(tokens, &doc); err != nil {
		t.Fatal(err)
	}
	value := doc.Color.Hover.Value
	if doc.Color.Type != "color" || value.Space != "srgb" || value.Components != [3]float64{1, 1, 1} || value.Alpha != 16.0/255 || value.Hex != "#FFFFFF" {
		t.Fatalf("invalid DTCG color for #FFFFFF10: %+v", value)
	}
}

func TestDTCGImportConvertsWholeColorReferences(t *testing.T) {
	requireInterchangeNode(t)
	input := interchangeFixture(t, "design.tokens.json", []byte(`{
  "$type": "color",
  "palette": {
    "source~/overlay": { "$value": { "colorSpace": "srgb", "components": [0.5, 0, 1], "hex": "#000000", "alpha": 0 } },
    "overlay": { "$ref": "#/palette/source~0~1overlay/$value" }
  },
  "color": {
    "hover-row": { "$value": "{palette.overlay}" },
    "link": { "$value": { "colorSpace": "srgb", "components": [0.2, 0.4, 0.6] } },
    "designer-annotation": { "$value": "{palette.overlay}" }
  }
}`))
	status, output, report := runInterchange(t, "import", "--base", "light", "--id", "design-import", input)
	if status != 0 || !strings.Contains(report, `"/color/designer-annotation": unmapped`) {
		t.Fatalf("import status %d: %s", status, report)
	}
	family, err := theme.ParseFamily("interchange-test", output)
	if err != nil {
		t.Fatal(err)
	}
	variant := family.Variants[0]
	if family.ID != "design-import" || variant.Base != "light" || variant.Colors["hover-row"] != "#8000FF00" || variant.Colors["link"] != "#336699" {
		t.Fatalf("wrong imported family: %+v", family)
	}
}

func TestDTCGSelectedVariantKeepsStrictPalette(t *testing.T) {
	requireInterchangeNode(t)
	schema, contract := theme.CurrentFormat()
	darkColors := map[string]string{"graph-edge": "#D0DFEE"}
	lightColors := map[string]string{"graph-edge": "#38495A"}
	themeFamily := authorFamily{Schema: schema, Contract: contract, ID: "pair", Name: "Pair", Variants: []authorVariant{
		{ID: "night", Name: "Night", Scheme: "dark", Extends: "builtin:void", Colors: darkColors},
		{ID: "day", Name: "Day", Scheme: "light", Extends: "builtin:light", Colors: lightColors},
	}}
	data, err := json.Marshal(themeFamily)
	if err != nil {
		t.Fatal(err)
	}
	input := interchangeFixture(t, "pair.theme.json", data)
	if ambiguousStatus, tokens, report := runInterchange(t, "export", input); ambiguousStatus != 2 || len(tokens) != 0 || !strings.Contains(report, "--variant") {
		t.Fatalf("ambiguous export status %d: %s\n%s", ambiguousStatus, report, tokens)
	}
	status, tokens, report := runInterchange(t, "export", "--variant", "pair/day", input)
	if status != 0 {
		t.Fatalf("export status %d: %s", status, report)
	}
	path := interchangeFixture(t, "day.tokens.json", tokens)
	status, output, report := runInterchange(t, "import", path)
	if status != 0 {
		t.Fatalf("import status %d: %s", status, report)
	}
	family, err := theme.ParseFamily("interchange-test", output)
	if err != nil {
		t.Fatal(err)
	}
	variant := family.Variants[0]
	if family.ID != "pair" || variant.Name != "Day" || variant.Scheme != "light" || variant.Colors["graph-edge"] != lightColors["graph-edge"] {
		t.Fatalf("wrong selected colors: %+v", variant)
	}
	out := interchangeFixture(t, "day.theme.json", output)
	if lintStatus, findings, diag := runInterchange(t, "lint", out); lintStatus != 0 {
		t.Fatalf("strict lint status %d: %s\n%s", lintStatus, diag, findings)
	}
}

func TestDTCGImportRejectsUnsupportedColorValues(t *testing.T) {
	for _, test := range []struct{ name, colorGroup, reason string }{
		{"wide gamut", `"accent":{"$value":{"colorSpace":"display-p3","components":[1,0,0],"hex":"#FF0000"}}`, "only the DTCG srgb color space"},
		{"null alpha", `"accent":{"$value":{"colorSpace":"srgb","components":[1,0,0],"alpha":null}}`, "alpha must be a number"},
		{"invalid component", `"accent":{"$value":{"colorSpace":"srgb","components":[1.1,0,0]}}`, "component 0 must be a number"},
		{"cycle", `"accent":{"$value":"{color.link}"},"link":{"$value":"{color.accent}"}`, "reference cycle"},
		{"external pointer", `"accent":{"$ref":"https://example.com/tokens.json#/accent/$value"}`, "must be a local pointer"},
		{"component pointer", `"accent":{"$ref":"#/color/link/$value/components/0"}`, "must address a whole token"},
		{"inherited group", `"$extends":"{palette}","accent":{"$value":"{palette.accent}"}`, "group inheritance is not supported"},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := `{"$extensions":{"dev.omniview.theme":{"scheme":"dark"}},"color":{"$type":"color",` + test.colorGroup + `}}`
			input := interchangeFixture(t, "unsupported.tokens.json", []byte(data))
			status, output, report := runInterchange(t, "import", input)
			if status != 1 || len(output) != 0 || !strings.Contains(report, test.reason) {
				t.Fatalf("expected %q without output, got %d: %s\n%s", test.reason, status, report, output)
			}
		})
	}
}

func TestVSCodeFixtureImportsPassStrictLint(t *testing.T) {
	t.Parallel()
	requireInterchangeNode(t)
	for _, test := range []struct {
		file, base, role, color string
	}{
		{"monokai-color-theme.json", "", "diff-added-bg", "#4b661680"},
		{"solarized-light-color-theme.json", "light", "ansi-red", "#dc322f"},
	} {
		t.Run(test.file, func(t *testing.T) {
			t.Parallel()
			input := filepath.Join("testdata", "vscode", test.file)
			output := filepath.Join(t.TempDir(), "import.theme.json")
			args := []string{"import", "--format", "vscode", "--out", output, input}
			if test.base != "" {
				args = append(args, "--base", test.base)
			}
			status, _, report := runInterchange(t, args...)
			if status != 0 {
				t.Fatalf("import status %d: %s", status, report)
			}
			family, err := theme.ParseFamily("interchange-test", interchangeRead(t, output))
			if err != nil {
				t.Fatal(err)
			}
			colors := family.Variants[0].Colors
			if got := colors[test.role]; got != test.color {
				t.Fatalf("%s color changed from %s to %s\n%s", test.role, test.color, got, report)
			}
			checkFixtureReport(t, input, colors, report)
			status, lint, diag := runInterchange(t, "lint", "--json", output)
			if status != 0 {
				t.Fatalf("strict lint status %d: %s\n%s", status, diag, lint)
			}
		})
	}
}

func checkFixtureReport(t *testing.T, input string, colors map[string]string, report string) {
	t.Helper()
	data, err := normalizeJSONC(interchangeRead(t, input))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseInterchangeObject(data)
	if err != nil {
		t.Fatal(err)
	}
	workbench, ok := doc["colors"].(map[string]any)
	if !ok {
		t.Fatal("fixture has no workbench colors")
	}
	for key, value := range workbench {
		path := strconv.Quote("/colors/" + key)
		if role, mapped := vscodeColorRoles[key]; !strings.Contains(report, path+":") && (!mapped || colors[role] != value) {
			t.Errorf("color %s neither imported unchanged nor reported", key)
		}
	}
	textMate, ok := doc["tokenColors"].([]any)
	if !ok {
		t.Fatal("fixture has no TextMate rules")
	}
	for index := range textMate {
		path := fmt.Sprintf(`"/tokenColors/%d": unmapped`, index)
		if !strings.Contains(report, path) {
			t.Errorf("missing diagnostic for %s", path)
		}
	}
}

func TestVSCodeJSONCReportsRejectedAndUnmappedEntries(t *testing.T) {
	requireInterchangeNode(t)
	input := interchangeFixture(t, "mixed.json", []byte("\ufeff"+`{
  // Keep comment markers inside the name.
  "$schema": "https://example.com/vscode-color-theme.json",
  "name": "Keep /* this */ // and \"quotes\"",
  "type": "hcDark",
  "include": "unopened/parent.json",
  "colors": {
    "diffEditor.insertedTextBackground": "#1a2b", /* fails high-contrast text */
    "diffEditor.removedTextBackground": "#2018", /* valid short alpha */
    "foreground": "#000",
    "input.border": null,
    "not/known~color": "#123",
  },
  "tokenColors": [{"scope":"example"},],
  "semanticTokenColors": {"type:go":"#fff",},
}`))
	status, data, report := runInterchange(t, "import", "--format", "vscode", input)
	if status != 0 {
		t.Fatalf("import status %d: %s", status, report)
	}
	for _, want := range []string{
		`"/colors/foreground": rejected: fg = #000000`, "body-text:fg/bg-window",
		`"/colors/diffEditor.insertedTextBackground": rejected: diff-added-bg = #11aa22bb`, "body-text:fg-editor/diff-added-bg",
		`"/colors/input.border": unmapped`, `"/colors/not~1known~0color": unmapped`,
		`"/include": unmapped`, `"/$schema": unmapped`, `"/tokenColors/0": unmapped`, `"/semanticTokenColors/type:go": unmapped`,
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report does not name %q:\n%s", want, report)
		}
	}
	family, err := theme.ParseFamily("interchange-test", data)
	if err != nil {
		t.Fatal(err)
	}
	variant := family.Variants[0]
	if variant.Name != `Keep /* this */ // and "quotes"` || variant.Contrast != "high" ||
		variant.Colors["diff-removed-bg"] != "#22001188" || variant.Colors["diff-added-bg"] == "#11aa22bb" ||
		variant.Colors["fg"] == "#000000" {
		t.Fatalf("unexpected high contrast variant: %+v", variant)
	}
	out := interchangeFixture(t, "mixed.theme.json", data)
	if lintStatus, findings, diag := runInterchange(t, "lint", out); lintStatus != 0 {
		t.Fatalf("strict lint status %d: %s\n%s", lintStatus, diag, findings)
	}
	status, data, report = runInterchange(t, "import", "--format", "vscode", "--base", "void", input)
	if status != 1 || len(data) != 0 || !strings.Contains(report, "conflicts with VS Code theme type") {
		t.Fatalf("high contrast downgrade was not refused: %d\n%s\n%s", status, report, data)
	}
}

func TestVSCodeRetainsCoupledColorsAcrossBatches(t *testing.T) {
	requireInterchangeNode(t)
	input := interchangeFixture(t, "coupled.json", []byte(`{
  "type": "dark",
  "colors": {
    "button.background": "#fff",
    "button.foreground": "#000",
    "diffEditor.removedTextBackground": "#2018",
    "foreground": "#000"
  }
}`))
	status, data, report := runInterchange(t, "import", "--format", "vscode", input)
	if status != 0 {
		t.Fatalf("import status %d: %s", status, report)
	}
	family, err := theme.ParseFamily("interchange-test", data)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"accent": "#ffffff", "fg-over-accent": "#000000", "diff-removed-bg": "#22001188"}
	if got := family.Variants[0].Colors; !maps.Equal(got, want) {
		t.Fatalf("expected the paired button colors and the passing diff color: got %v\n%s", got, report)
	}
	if !strings.Contains(report, `"/colors/foreground": rejected: fg = #000000`) ||
		strings.Contains(report, `"/colors/button.`) || strings.Contains(report, `"/colors/diffEditor.`) {
		t.Fatalf("expected only the invalid foreground to be rejected:\n%s", report)
	}
}

func TestVSCodeFailsWithoutStrictSourceColors(t *testing.T) {
	requireInterchangeNode(t)
	input := interchangeFixture(t, "low-contrast.json", []byte(`{"type":"dark","colors":{"foreground":"#000","unknown":"#123"}}`))
	output := filepath.Join(t.TempDir(), "not-a-theme.json")
	status, _, report := runInterchange(t, "import", "--format", "vscode", "--out", output, input)
	if status != 1 || !strings.Contains(report, `"/colors/foreground": rejected`) || !strings.Contains(report, `"/colors/unknown": unmapped`) {
		t.Fatalf("failed import omitted source diagnostics: %d\n%s", status, report)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("import wrote output despite rejecting every source color: %v", err)
	}
}

func TestVSCodeJSONCStillRejectsInvalidJSON(t *testing.T) {
	for _, test := range []struct{ name, source, reason string }{
		{"duplicate", `{"colors":{"foreground":"#fff","foreground":"#123"}}`, "duplicate"},
		{"stray comma", `{"colors":{,},"type":"dark"}`, "invalid character"},
		{"double trailing comma", `{"colors":{"foreground":"#fff",/* extra */,},"type":"dark"}`, "invalid character"},
		{"split number", `{"colors":{"input.border":1/* not part of the number */2},"type":"dark"}`, "invalid character"},
		{"unclosed comment", `{"colors":{} /*`, "unterminated JSONC block comment"},
		{"unfinished string escape", `{"name":"Escaped\`, "unterminated JSONC string"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := interchangeFixture(t, "invalid.json", []byte(test.source))
			status, data, report := runInterchange(t, "import", "--format", "vscode", input)
			if status != 1 || len(data) != 0 || !strings.Contains(report, test.reason) {
				t.Fatalf("expected %q without output, got %d: %s\n%s", test.reason, status, report, data)
			}
		})
	}
}
