package removalgate_test

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The removal gates keep what a phase deletes from coming back. The tool
// catalog gates (the host's tool catalog plan, section 12) cover the custom
// tools lane: its package, `pkg/v1/tools`, and its capability,
// `capability.Tools`. Both go in TC1, which turns the gate on in the same
// change that deletes them. TC0 adds the test with every gate off. The
// manifest gates (compatibility K1) cover what the manifest package no longer
// carries; each is on from the change that deletes it.
//
// One walk of the module serves every gate. It reads each Go file once (and
// each YAML file, for the gates that name it) and skips this file, which spells
// each pattern out, and the trees that are not source: `.git`, `node_modules`,
// `vendor`, every `testdata` folder, and generated `*.pb.go` files.
type removalGate struct {
	name string
	// phase is the phase (a tool catalog TC or a compatibility K) that deletes what the gate forbids, and so turns it on.
	phase   string
	on      bool
	pattern *regexp.Regexp
	// found is a line the pattern must match and clean one it must not: they keep a gate that is still off from rotting.
	found, clean string
	// extensions are the file extensions the gate reads; none means Go files only.
	extensions []string
	// except lists slash-separated path prefixes the gate does not read: the files that keep the thing on purpose.
	except []string
	// allow, when set, names the lines that are not hits even if the pattern matches them.
	allow *regexp.Regexp
	// literals makes a Go file match only inside its string literals: pattern runs on each line of a
	// literal's decoded text (so an escaped newline is a newline), and never on an identifier, a short
	// variable declaration, a struct field or a comment. Other files match by line.
	literals bool
	// tags, with literals, also matches the text of a Go string literal as a struct tag.
	tags *regexp.Regexp
}

const removalTestFile = "internal/removalgate/removal_test.go"

func (g removalGate) reads(extension string) bool {
	if len(g.extensions) == 0 {
		return extension == ".go"
	}
	return slices.Contains(g.extensions, extension)
}

func (g removalGate) excepts(relative string) bool {
	return slices.ContainsFunc(g.except, func(prefix string) bool { return strings.HasPrefix(relative, prefix) })
}

//nolint:exhaustruct // A table: each row names what it forbids.
func removalGates() []removalGate {
	return []removalGate{
		{
			name: "no pkg/v1/tools package", phase: "TC1", on: true,
			pattern: regexp.MustCompile(`pkg/v1/tools\b`),
			found:   `sdktools "github.com/omniviewdev/plugin-sdk/pkg/v1/tools"`,
			clean:   `"github.com/omniviewdev/plugin-sdk/pkg/action"`,
		},
		{
			name: "no capability.Tools", phase: "TC1", on: true,
			pattern: regexp.MustCompile(`\bTools\s+Capability\s*=|\bcapability\.Tools\b`),
			found:   `Tools Capability = "tools"`, clean: `Resource Capability = "resource"`,
		},
		{
			name: "no PluginMeta.GenerateHandshakeConfig", phase: "K1", on: true,
			pattern: regexp.MustCompile(`\bGenerateHandshakeConfig\b`),
			found:   `handshake := meta.GenerateHandshakeConfig()`, clean: `handshake := sdk.HandshakeConfig(id)`,
		},
		{
			// PluginContext.PluginConfig and Session.PluginConfig are the live settings provider; the deleted type is
			// config.PluginConfig and the helpers that put it in a context.
			name: "no config.PluginConfig", phase: "K2", on: true,
			pattern: regexp.MustCompile(`\bconfig\.PluginConfig\b|\btype PluginConfig struct\b|` +
				`\b(PluginConfigFromContext|NewPluginConfig|NewEmptyPluginConfig|WithPluginConfig)\b`),
			found: `cfg := config.PluginConfigFromContext(ctx)`,
			clean: `ctx = WithSession(ctx, Session{PluginConfig: provider})`,
		},
		{
			// The lifecycle server and the wire keep their own SDKProtocolVersion; the manifest field is what left.
			name: "no PluginMeta.SDKProtocolVersion", phase: "K1", on: true,
			pattern: regexp.MustCompile(`\bmeta\.SDKProtocolVersion\b|\bPluginMeta\{[^}]*\bSDKProtocolVersion\b|` +
				`\bSDKProtocolVersion\s+int\s+` + "`" + `json:"sdk_protocol_version"`),
			found: `if p.meta.SDKProtocolVersion > 0 {`, clean: `SDKProtocolVersion: CurrentProtocolVersion,`,
		},
		{
			name: "no effectiveProtocolVersion", phase: "K1", on: true,
			pattern: regexp.MustCompile(`\beffectiveProtocolVersion\b`),
			found:   `version := p.effectiveProtocolVersion()`, clean: `CurrentProtocolVersion: p.pluginMap,`,
		},
		{
			name: "no PluginComponents", phase: "K1", on: true,
			pattern: regexp.MustCompile(`\bPluginComponents\b`),
			found:   `Components config.PluginComponents`, clean: `Accent config.PluginTheme`,
		},
		{
			name: "no PluginResourceComponent", phase: "K1", on: true,
			pattern: regexp.MustCompile(`\bPluginResourceComponent\b`),
			found:   `type PluginResourceComponent struct {`, clean: `type PluginResourceSpec struct {`,
		},
		{
			name: "no PluginComponentArea", phase: "K1", on: true,
			pattern: regexp.MustCompile(`\bPluginComponentArea\w*\b`),
			found:   `Area: config.PluginComponentAreaSidebar,`, clean: `Area: "SIDEBAR",`,
		},
		{
			// A bare key at the start of a line or after `{` or `,` (a flow mapping), or a quoted key at the
			// start of a line. In a Go file the same pattern runs only on the text of string literals (and the
			// struct tags of the removed fields), so `counter, components := 0, 0` and a struct field are not
			// matched. A quoted key inside a flow mapping is not matched: it reads as JSON, where "components"
			// is a common member (OpenAPI, DTCG colors), and the JSON decode is lenient.
			// state_isolation.schema_version is live: an indented block key is not matched, and a line that
			// names state_isolation is allowed. The tags of schema_version and components are not matched
			// either: the isolation block, the crash report and the DTCG color carry live ones.
			// The files that keep a key on purpose are the retired table and its tests; the fixtures that
			// are refused or hold the old serialiser's bytes sit in testdata, which no gate reads.
			name: "no retired key in a manifest", phase: "K1", on: true,
			pattern: regexp.MustCompile(
				`(^|[{,]\s*)(schema_version|sdk_protocol_version|dependencies|components)\s*:` +
					`|^["'](schema_version|sdk_protocol_version|dependencies|components)["']\s*:`),
			allow:    regexp.MustCompile(`state_isolation`),
			literals: true,
			tags:     regexp.MustCompile(`(^|\s)(json|yaml):"(sdk_protocol_version|dependencies)[",]`),
			found:    `sdk_protocol_version: 1`, clean: `  schema_version: 1`,
			extensions: []string{".go", ".yaml", ".yml"},
			except:     []string{"pkg/config/retired.go", "pkg/config/meta_strict_test.go"},
		},
	}
}

func skippedDirs() map[string]bool {
	return map[string]bool{".git": true, "node_modules": true, "vendor": true, "testdata": true}
}

// moduleRoot is the directory with go.mod above the test's working directory.
func moduleRoot(tb testing.TB) string {
	tb.Helper()
	dir, err := os.Getwd()
	require.NoError(tb, err)
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(tb, dir, parent, "no go.mod above the working directory")
		dir = parent
	}
}

// scanGate lists, as "path:line: text", every hit of one gate.
func scanGate(tb testing.TB, root string, gate removalGate) []string {
	tb.Helper()
	hits, _ := scanGates(tb, root, []removalGate{gate})
	return hits[gate.name]
}

// scanGates walks the module once and lists, per gate name, every hit as "path:line: text". It also
// returns the number of files it read.
func scanGates(tb testing.TB, root string, gates []removalGate) (map[string][]string, int) {
	tb.Helper()
	hits := map[string][]string{}
	files := 0
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if skippedDirs()[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		relative = filepath.ToSlash(relative)
		if relative == removalTestFile || strings.HasSuffix(relative, ".pb.go") {
			return nil
		}
		extension := filepath.Ext(path)
		applicable := applicableGates(gates, extension, relative)
		if len(applicable) == 0 {
			return nil
		}
		source, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		files++
		scanSource(hits, relative, extension, source, applicable)
		return nil
	})
	require.NoError(tb, walkErr)
	return hits, files
}

// applicableGates lists the gates that read a file of this extension and do not except its path.
func applicableGates(gates []removalGate, extension, relative string) []removalGate {
	var applicable []removalGate
	for _, gate := range gates {
		if gate.reads(extension) && !gate.excepts(relative) {
			applicable = append(applicable, gate)
		}
	}
	return applicable
}

// scanSource adds the hits of every applicable gate in one file's bytes. The file is split into lines
// once and lexed into literals once, however many gates read it.
func scanSource(hits map[string][]string, relative, extension string, source []byte, applicable []removalGate) {
	var literals []literal
	lexed := false
	lines := strings.Split(string(source), "\n")
	for _, gate := range applicable {
		if gate.literals && extension == ".go" {
			if !lexed {
				literals, lexed = goLiterals(source), true
			}
			hits[gate.name] = append(hits[gate.name], gate.literalHits(relative, literals)...)
		} else {
			hits[gate.name] = append(hits[gate.name], gate.lineHits(relative, lines)...)
		}
	}
}

// literal is the decoded text of one Go string literal and the line it starts on.
type literal struct {
	line int
	text string
}

// goLiterals lists the string literals of a Go file. Comments and identifiers are not literals.
func goLiterals(source []byte) []literal {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(source))
	var lexer scanner.Scanner
	lexer.Init(file, source, nil, 0)
	var out []literal
	for {
		pos, tok, text := lexer.Scan()
		if tok == token.EOF {
			return out
		}
		if tok != token.STRING {
			continue
		}
		if value, err := strconv.Unquote(text); err == nil {
			out = append(out, literal{line: fset.Position(pos).Line, text: value})
		}
	}
}

func (g removalGate) hit(line string) bool {
	return g.pattern.MatchString(line) && (g.allow == nil || !g.allow.MatchString(line))
}

func (g removalGate) lineHits(relative string, lines []string) []string {
	var hits []string
	for i, line := range lines {
		if g.hit(line) {
			hits = append(hits, relative+":"+strconv.Itoa(i+1)+": "+strings.TrimSpace(line))
		}
	}
	return hits
}

func (g removalGate) literalHits(relative string, literals []literal) []string {
	var hits []string
	for _, lit := range literals {
		if g.tags != nil && g.tags.MatchString(lit.text) {
			hits = append(hits, relative+":"+strconv.Itoa(lit.line)+": "+strings.TrimSpace(lit.text))
		}
		for i, line := range strings.Split(lit.text, "\n") {
			if g.hit(line) {
				hits = append(hits, relative+":"+strconv.Itoa(lit.line+i)+": "+strings.TrimSpace(line))
			}
		}
	}
	return hits
}

// The gates that are on pass over the module, which one walk reads once for all of them. While every
// gate is off the tree is not read at all.
func TestRemovalGates(t *testing.T) {
	var on []removalGate
	for _, gate := range removalGates() {
		if gate.on {
			on = append(on, gate)
		}
	}
	if len(on) == 0 {
		return
	}
	hits, files := scanGates(t, moduleRoot(t), on)
	t.Logf("%d gates read %d files in one walk", len(on), files)
	for _, gate := range on {
		t.Run(gate.name, func(t *testing.T) {
			require.Empty(t, hits[gate.name], "deleted in %s and must not come back", gate.phase)
		})
	}
}

// Many gates cost one walk: a file is read once however many gates apply to it.
func TestScanGatesReadEachFileOnce(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"a.go", "b.go", "c.yaml", "testdata/d.go", "vendor/e.go", "f.pb.go", "g.md"} {
		path = filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("package p\n"), 0o600))
	}
	gates := []removalGate{
		{name: "one", pattern: regexp.MustCompile(`x`)},
		{name: "two", pattern: regexp.MustCompile(`y`)},
		{name: "three", pattern: regexp.MustCompile(`z`), extensions: []string{".go", ".yaml"}},
	}
	_, files := scanGates(t, root, gates)
	require.Equal(t, 3, files, "a.go, b.go and c.yaml, once each")
}

// Every gate, on or off, catches the line it exists for and lets a clean line
// pass, and every gate is named once.
func TestRemovalGatePatterns(t *testing.T) {
	names := map[string]bool{}
	for _, gate := range removalGates() {
		require.False(t, names[gate.name], "gate %q is listed twice", gate.name)
		names[gate.name] = true
		require.True(t, gate.pattern.MatchString(gate.found), "gate %q does not match %q", gate.name, gate.found)
		require.False(t, gate.pattern.MatchString(gate.clean), "gate %q matches %q", gate.name, gate.clean)
		require.Regexp(t, `^(TC|K)[0-9]$`, gate.phase)
	}
}

// A gate skips dependencies and this file, reads only Go files, and reports where a hit is.
func TestScanGate(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		path = filepath.Join(root, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	}
	write("pkg/user/user.go", "package user\n\nimport _ \"example.invalid/plugin-sdk/pkg/v1/tools\"\n")
	write("pkg/user/clean.go", "package user\n")
	write("internal/removalgate/removal_test.go", "package removalgate\n\nconst name = \"pkg/v1/tools\"\n")
	write("node_modules/dep/dep.go", "package dep\n\nconst name = \"pkg/v1/tools\"\n")
	write("docs/tools.md", "pkg/v1/tools\n")

	gate := removalGate{
		name: "scan", phase: "TC1", on: true, pattern: regexp.MustCompile(`pkg/v1/tools\b`), found: "", clean: "",
	}
	hit := "pkg/user/user.go:3: import _ \"example.invalid/plugin-sdk/pkg/v1/tools\""
	require.Equal(t, []string{hit}, scanGate(t, root, gate))
}

// The retired-key gate is the real row of the table, run over the spellings a
// retired key can have in a manifest, a flow mapping, a quoted key and a Go
// string (raw, interpreted with an escaped newline, or with escaped quotes).
// A Go identifier, short variable declaration, struct field, comment or map
// key is never a manifest key; the live nested key and unrelated text pass.
func TestRetiredKeyGateReadsEverySpelling(t *testing.T) {
	var gate removalGate
	for _, candidate := range removalGates() {
		if candidate.name == "no retired key in a manifest" {
			gate = candidate
		}
	}
	require.NotNil(t, gate.pattern)
	require.True(t, gate.on)

	const escapedNewline, escapedQuote = `\n`, `\"`
	spellings := map[string]string{
		"manifest/plain.yaml":         "id: x\nschema_version: 1\n",
		"manifest/first-line.yaml":    "sdk_protocol_version: 1\n",
		"manifest/spaced.yaml":        "id: x\ndependencies : []\n",
		"manifest/double-quoted.yaml": "id: x\n\"sdk_protocol_version\": 1\n",
		"manifest/single-quoted.yml":  "id: x\n'dependencies': []\n",
		"manifest/flow.yaml":          "{id: x, components: {resource: []}}\n",
		"pkg/raw.go":                  "package p\n\nconst m = `id: x\nsdk_protocol_version: 1\n`\n",
		"pkg/escaped-newline.go": "package p\n\nconst m = \"id: x" + escapedNewline +
			"dependencies: [a]" + escapedNewline + "\"\n",
		"pkg/string-start.go": "package p\n\nconst m = \"schema_version: 1\"\n",
		"pkg/escaped-quote.go": "package p\n\nconst m = \"id: x" + escapedNewline +
			escapedQuote + "components" + escapedQuote + ": {}\"\n",
		"pkg/raw-components.go": "package p\n\nconst m = `id: x\ncomponents: 0\n`\n",
		"pkg/raw-flow.go":       "package p\n\nconst m = `{id: x, components: {}}`\n",
		"pkg/tag-deps.go": "package p\n\ntype T struct {\n" +
			"\tD []string `json:\"dependencies\" yaml:\"dependencies\"`\n}\n",
	}
	clean := map[string]string{
		"ok/nested.yaml":      "state_isolation:\n  schema_version: 1\n",
		"ok/nested-flow.yaml": "state_isolation: {schema_version: 1, sdk_revision: a}\n",
		"ok/nested-go.go":     "package p\n\nconst m = \"id: x" + escapedNewline + "state_isolation: {schema_version: 1}\"\n",
		"ok/tags.go": "package p\n\ntype T struct {\n" +
			"\tV int `json:\"schema_version\" yaml:\"schema_version,omitempty\"`\n}\n",
		"ok/words.go":   "package p\n\n// The dependencies: a list.\nvar v = meta.Dependencies\n",
		"ok/other.md":   "schema_version: 1\n",
		"ok/openapi.go": "package p\n\nconst m = `{\"paths\":{},\"components\":{\"schemas\":{}}}`\n",
		"ok/color.go":   "package p\n\nconst m = `{ \"colorSpace\": \"srgb\", \"components\": [0.5, 0, 1] }`\n",
		// A Go local, a struct field with a key, an identifier key and a string key of a map literal, a comment.
		"ok/local.go":      "package p\n\nfunc f() int {\n\tcounter, components := 0, 0\n\treturn counter + components\n}\n",
		"ok/local-line.go": "package p\n\nfunc f() {\n\tcounter, components := 0, 0\n\t_, _ = counter, components\n}\n",
		"ok/map-ident.go": "package p\n\ntype T struct{ components int }\n\nvar v = T{components: 0}\n" +
			"var w = map[string]int{components: 0}\n",
		"ok/map-string.go": "package p\n\nvar v = map[string]int{\"components\": 0, \"dependencies\": 1}\n",
		"ok/field.go":      "package p\n\ntype T struct {\n\tdependencies []string\n\tschema_version int\n}\n",
		"ok/comment.go":    "package p\n\n// components: the list\n/* schema_version: 1 */\nvar v = 1\n",
		"ok/live-tags.go": "package p\n\ntype T struct {\n" +
			"\tV int `json:\"schema_version\" yaml:\"schema_version\"`\n\tC []float64 `json:\"components\"`\n}\n",
	}
	root := t.TempDir()
	for _, files := range []map[string]string{spellings, clean} {
		for path, text := range files {
			path = filepath.Join(root, filepath.FromSlash(path))
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
			require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		}
	}
	found := map[string]bool{}
	for _, hit := range scanGate(t, root, gate) {
		path, _, _ := strings.Cut(hit, ":")
		found[path] = true
	}
	for path := range spellings {
		require.True(t, found[path], "the gate misses %s", path)
	}
	for path := range clean {
		require.False(t, found[path], "the gate flags %s", path)
	}
}

// The testdata folders hold what is refused or what the old serialiser wrote,
// on purpose: no gate reads them.
func TestScanGateSkipsTestdata(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"schema/testdata/reject/a.yaml", "pkg/testdata/b.yaml", "pkg/c.yaml"} {
		path = filepath.Join(root, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("schema_version: 1\n"), 0o600))
	}
	gate := removalGate{name: "scan", pattern: regexp.MustCompile(`^schema_version\s*:`), extensions: []string{".yaml"}}
	require.Equal(t, []string{"pkg/c.yaml:1: schema_version: 1"}, scanGate(t, root, gate))
}

// A gate that names more extensions reads those files too, and skips the
// paths it excepts.
func TestScanGateExtensionsAndExceptions(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		path = filepath.Join(root, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	}
	write("examples/plugin.yaml", "id: acme\nschema_version: 1\n")
	write("examples/nested.yaml", "state_isolation:\n  schema_version: 1\n")
	write("schema/reject/retired.yaml", "schema_version: 1\n")
	write("docs/manifest.md", "schema_version: 1\n")

	gate := removalGate{
		name: "scan", phase: "K1", on: true, pattern: regexp.MustCompile(`^schema_version\s*:`), found: "", clean: "",
		extensions: []string{".yaml"}, except: []string{"schema/reject/"},
	}
	require.Equal(t, []string{"examples/plugin.yaml:2: schema_version: 1"}, scanGate(t, root, gate))
}
