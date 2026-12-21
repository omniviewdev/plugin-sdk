package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/theme/cli"
)

func TestStandaloneThemeWorkflow(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds and runs the standalone theme CLI")
	}
	requireNode(t)
	work := t.TempDir()
	binary := filepath.Join(work, "ov")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "GOWORK=off")
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)
	run := func(status int, args ...string) (string, string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, append([]string{"theme"}, args...)...)
		cmd.Dir = work
		var out, diagnostics bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diagnostics
		runErr := cmd.Run()
		if status == 0 {
			require.NoError(t, runErr, "%v: %s\n%s", args, out.String(), diagnostics.String())
		} else {
			var exited *exec.ExitError
			require.ErrorAs(t, runErr, &exited)
			require.Equal(t, status, exited.ExitCode(), "%v: %s\n%s", args, out.String(), diagnostics.String())
		}
		return out.String(), diagnostics.String()
	}

	run(0, "new", "aurora")
	original := readVariants(t, work, "aurora")
	require.Equal(t, []variantSummary{
		{ID: "dark", Scheme: "dark", Contrast: "normal", Extends: "builtin:void"},
		{ID: "light", Scheme: "light", Contrast: "normal", Extends: "builtin:light"},
		{ID: "hc-dark", Scheme: "dark", Contrast: "high", Extends: "builtin:high-contrast-dark"},
		{ID: "hc-light", Scheme: "light", Contrast: "high", Extends: "builtin:high-contrast-light"},
	}, original)
	outputText, _ := run(0, "lint", "aurora", "--json")
	var report cli.LintReport
	require.NoError(t, json.Unmarshal([]byte(outputText), &report))
	for _, finding := range report.Findings {
		require.NotEqual(t, "error", finding.Severity)
	}

	run(0, "new", "morning", "--from", "light")
	require.Equal(t, original[1:2], readVariants(t, work, "morning"))
	seed := `{"schema":"omniview.theme/v1","contract":3,"id":"seed","name":"Seed","variants":[{"id":"night","name":"Night","scheme":"dark","extends":"builtin:void","colors":{"fg-secondary":"#98A4B0","border-control":"#808A98","link":"#98D8FF","status-info":"#B4DAFF"},"syntaxStyle":{"syntax-comment":"italic"}}]}`
	require.NoError(t, os.WriteFile(filepath.Join(work, "seed.theme.json"), []byte(seed), 0o600))
	run(0, "new", "remix", "--from", "seed.theme.json", "--variants", "hc-light,dark")
	require.Equal(t, []variantSummary{original[3], original[0]}, readVariants(t, work, "remix"))
	seeded, _ := run(0, "report", "remix")
	require.Contains(t, seeded, "link #98D8FF: set")
	require.NoError(t, os.WriteFile(filepath.Join(work, "aurora", "build.sh"), []byte("#!/bin/sh\nexit 17\n"), 0o700))
	run(0, "pack", "aurora")
	packed := filepath.Join(work, "aurora.tar.gz")
	files := archiveFiles(t, packed)
	require.Len(t, files, 4)
	require.Contains(t, files["plugin.yaml"], "id: aurora")
	require.Contains(t, files["README.md"], "ov theme lint")
	require.Contains(t, files["LICENSE"], "Choose a license")
	require.Contains(t, files["themes/aurora.theme.json"], `"id": "hc-light"`)
	run(0, "pack", "aurora", "--out", "repacked.tar.gz")
	originalArchive, err := os.ReadFile(packed)
	require.NoError(t, err)
	repackedArchive, err := os.ReadFile(filepath.Join(work, "repacked.tar.gz"))
	require.NoError(t, err)
	require.Equal(t, originalArchive, repackedArchive, "packing the same plugin must produce identical archives")
	_, diagnostics := run(5, "pack", "aurora")
	require.Contains(t, diagnostics, "theme_pack_failed")
	require.Equal(t, files, archiveFiles(t, packed), "pack must not overwrite an existing archive")
	_, diagnostics = run(5, "pack", "aurora", "--out", "aurora/")
	require.Contains(t, diagnostics, "archive path must name a file")
	require.NoFileExists(t, filepath.Join(work, "aurora", "aurora"))

	_, diagnostics = run(2, "new", "no-write", "--variants", "dark,dark")
	require.Contains(t, diagnostics, "duplicate variant")
	require.NoDirExists(t, filepath.Join(work, "no-write"))
}

func TestLintJSONContract(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "schema", "theme", "lint", "v1.json"))
	require.NoError(t, err)
	var document any
	require.NoError(t, json.Unmarshal(data, &document))
	compiler := jsonschema.NewCompiler()
	const location = "https://omniview.dev/schema/theme/lint/v1.json"
	require.NoError(t, compiler.AddResource(location, document))
	schema, err := compiler.Compile(location)
	require.NoError(t, err)
	runJSON := func(t *testing.T, wantExit int, paths ...string) string {
		t.Helper()
		out := runAuthor(t, wantExit, append([]string{"lint", "--json=1"}, paths...)...)
		var value any
		require.NoError(t, json.Unmarshal([]byte(out), &value))
		require.NoError(t, schema.Validate(value), "%s", out)
		return out
	}

	t.Run("schema finding", func(t *testing.T) {
		out := runJSON(t, 1, writeLintFamily(t, "", `,"css":"not a token"`))
		require.Contains(t, out, `"rule":"schema"`)
		require.Contains(t, out, "css")
	})
	t.Run("misuse", func(t *testing.T) {
		out := runJSON(t, 2, "first.theme.json", "second.theme.json")
		require.Contains(t, out, `"code":"usage"`)
	})
	t.Run("compiler unavailable", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		out := runJSON(t, 5, writeLintFamily(t, "", ""))
		require.Contains(t, out, `"code":"theme_lint_failed"`)
		require.Contains(t, out, "requires Node.js on PATH")
	})
	t.Run("contrast finding", func(t *testing.T) {
		requireNode(t)
		path := writeLintFamily(t, `,"fg":"#191A1C"`, "")
		var report cli.LintReport
		require.NoError(t, json.Unmarshal([]byte(runJSON(t, 1, path)), &report))
		require.True(t, slices.ContainsFunc(report.Findings, func(finding cli.LintFinding) bool {
			return finding.File == path && finding.Variant == "night" && finding.Role == "fg" &&
				finding.Severity == "error" && finding.Rule == "body-text:fg/bg-island@bg-window"
		}), "expected a located contrast error")
	})
	t.Run("warnings do not fail", func(t *testing.T) {
		requireNode(t)
		out := runJSON(t, 0, writeLintFamily(t, `,"syntax-comment":"#202020"`, ""))
		require.Contains(t, out, `"rule":"syntax:syntax-comment/bg-editor`)
		require.Contains(t, out, `"severity":"warning"`)
		require.NotContains(t, out, `"severity":"error"`)
	})
	t.Run("ignores node preloads", func(t *testing.T) {
		requireNode(t)
		t.Setenv("NODE_OPTIONS", "--require="+filepath.Join(t.TempDir(), "missing.js"))
		runJSON(t, 0, writeLintFamily(t, "", ""))
	})
}

func TestThemeExamplesPassStrictLint(t *testing.T) {
	requireNode(t)
	for _, example := range []string{"minimal", "complete"} {
		t.Run(example, func(t *testing.T) {
			runAuthor(t, 0, "lint", filepath.Join("..", "..", "examples", "themes", example))
		})
	}
}

func runAuthor(t *testing.T, wantExit int, args ...string) string {
	t.Helper()
	var out, diagnostics bytes.Buffer
	status := run(t.Context(), append([]string{"theme"}, args...), &out, &diagnostics)
	require.Equal(t, wantExit, status, "%s\n%s", out.String(), diagnostics.String())
	require.Empty(t, diagnostics.String())
	return out.String()
}

func writeLintFamily(t *testing.T, colors, fields string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.theme.json")
	family := `{"schema":"omniview.theme/v1","contract":3,"id":"sample","name":"Sample",` +
		`"variants":[{"id":"night","name":"Night","scheme":"dark","extends":"builtin:void",` +
		`"colors":{"fg-secondary":"#98A4B0","border-control":"#808A98","link":"#98D8FF","status-info":"#B4DAFF"` +
		colors + `}` + fields + `}]}`
	require.NoError(t, os.WriteFile(path, []byte(family), 0o600))
	return path
}

func requireNode(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("theme compilation requires Node.js")
	}
}

type variantSummary struct {
	ID       string `json:"id"`
	Scheme   string `json:"scheme"`
	Contrast string `json:"contrast"`
	Extends  string `json:"extends"`
}

func readVariants(t *testing.T, work, id string) []variantSummary {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(work, id, "themes", id+".theme.json"))
	require.NoError(t, err)
	var family struct {
		Variants []variantSummary `json:"variants"`
	}
	require.NoError(t, json.Unmarshal(data, &family))
	return family.Variants
}

func archiveFiles(t *testing.T, path string) map[string]string {
	t.Helper()
	file, err := os.Open(path)
	require.NoError(t, err)
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	require.NoError(t, err)
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	contents := make(map[string]string)
	for {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		require.NoError(t, nextErr)
		require.Equal(t, byte(tar.TypeReg), header.Typeflag)
		require.Zero(t, header.Mode&0o111)
		require.NotContains(t, contents, header.Name)
		data, readErr := io.ReadAll(reader)
		require.NoError(t, readErr)
		contents[header.Name] = string(data)
	}
	return contents
}
