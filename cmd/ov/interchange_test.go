package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestInterchangeThroughTheBinary runs export and import through the built ov: the root's exit contract, not only
// the theme tree, decides these statuses and streams.
func TestInterchangeThroughTheBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds and runs ov")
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

	out, diagnostics := run(0, "export", "--format", "dtcg", "--out", "void.tokens.json", "void")
	require.Empty(t, out)
	require.Empty(t, diagnostics)
	tokens, err := os.ReadFile(filepath.Join(work, "void.tokens.json"))
	require.NoError(t, err)
	require.Contains(t, string(tokens), `"id": "void"`)

	out, diagnostics = run(0, "export", "--format", "dtcg", "--out", "-", "void")
	require.Equal(t, string(tokens), out, "--out - writes the same document to standard output")
	require.Empty(t, diagnostics)

	out, diagnostics = run(0, "import", "--format", "dtcg", "--out", "void.theme.json", "void.tokens.json")
	require.Empty(t, out)
	require.Empty(t, diagnostics)
	out, diagnostics = run(0, "lint", "void.theme.json")
	require.True(t, strings.HasSuffix(out, "Theme lint passed.\n"), out)
	require.Empty(t, diagnostics)

	out, diagnostics = run(5, "export", "--format", "dtcg", "--out", "void.tokens.json", "void")
	require.Empty(t, out, "an existing file is never overwritten")
	require.True(t, strings.HasPrefix(diagnostics, "theme_output: "), diagnostics)
	require.True(t, strings.HasSuffix(diagnostics, "file exists\n"), diagnostics)
	require.Equal(t, 1, strings.Count(diagnostics, "\n"), diagnostics)
	again, err := os.ReadFile(filepath.Join(work, "void.tokens.json"))
	require.NoError(t, err)
	require.Equal(t, string(tokens), string(again))

	out, diagnostics = run(1, "export", "--format", "dtcg", "no-such-builtin")
	require.Empty(t, out)
	require.Equal(t, "theme_builtin_unknown: unknown built-in theme \"no-such-builtin\"\n", diagnostics)

	out, diagnostics = run(2, "export", "--format", "json", "void")
	require.Empty(t, out)
	require.Equal(t, "usage: export format must be dtcg\n", diagnostics)

	fixture := filepath.Join("..", "..", "pkg", "theme", "cli", "testdata", "vscode", "monokai-color-theme.json")
	input, err := filepath.Abs(fixture)
	require.NoError(t, err)
	out, diagnostics = run(0, "import", "--format", "vscode", "--out", "monokai.theme.json", input)
	require.Empty(t, out)
	lines := strings.Split(strings.TrimSuffix(diagnostics, "\n"), "\n")
	require.Len(t, lines, 111, "one report line per unmapped or rejected key")
	require.Equal(t,
		`"`+input+`": "/colors/activityBar.background": unmapped: no Omniview role for this workbench color`,
		lines[0])
	for _, line := range lines {
		require.True(t, strings.HasPrefix(line, `"`+input+`": "/`), line)
	}
	out, diagnostics = run(0, "lint", "monokai.theme.json")
	require.True(t, strings.HasSuffix(out, "Theme lint passed.\n"), out)
	require.Empty(t, diagnostics)

	notVSCode := filepath.Join(work, "void.tokens.json")
	out, diagnostics = run(1, "import", "--format", "vscode", "--out", "second.theme.json", notVSCode)
	require.Empty(t, out)
	lines = strings.Split(strings.TrimSuffix(diagnostics, "\n"), "\n")
	require.True(t, strings.HasPrefix(lines[len(lines)-1], "theme_import: "), diagnostics)
	require.NoFileExists(t, filepath.Join(work, "second.theme.json"))
}
