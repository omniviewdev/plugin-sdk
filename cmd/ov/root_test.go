package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

func execute(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	status := run(t.Context(), args, &out, &diagnostics)
	return status, out.String(), diagnostics.String()
}

func TestHelpListsTheGroups(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {}} {
		status, out, diagnostics := execute(t, args...)
		require.Zero(t, status, "%v", args)
		require.Empty(t, diagnostics)
		require.Contains(t, out, "Author Omniview plugins")
		require.Regexp(t, `(?m)^  theme\s+Author and validate declarative Omniview themes`, out)
		require.NotContains(t, out, "completion")
	}
}

func TestThemeGroupHelp(t *testing.T) {
	status, out, diagnostics := execute(t, "theme", "--help")
	require.Zero(t, status)
	require.Empty(t, diagnostics)
	for _, command := range []string{"new", "lint", "report", "pack", "import", "export", "preview"} {
		require.Regexp(t, `(?m)^  `+command+`\s`, out)
	}
	require.Contains(t, out, "Exit status: 0 success, 1 invalid input, 2 command usage, 5 tool or I/O failure.")
}

func TestUnknownGroupIsAUsageError(t *testing.T) {
	status, out, diagnostics := execute(t, "no-such-group", "--json")
	require.Equal(t, 2, status)
	require.Empty(t, diagnostics)
	require.JSONEq(t, `{"error":{"code":"usage","message":"invalid command flags; see command help"}}`, out)

	status, out, diagnostics = execute(t, "no-such-group")
	require.Equal(t, 2, status)
	require.Empty(t, out)
	require.Equal(t, "usage: invalid command or arguments; see command help\n", diagnostics)
}

func TestUnknownRootFlagIsAUsageError(t *testing.T) {
	status, out, diagnostics := execute(t, "--no-such-flag")
	require.Equal(t, 2, status)
	require.Empty(t, out)
	require.Equal(t, "usage: invalid command flags; see command help\n", diagnostics)
}

func TestThemeUsageErrorKeepsItsText(t *testing.T) {
	status, out, diagnostics := execute(t, "theme", "new", "Not An ID")
	require.Equal(t, 2, status)
	require.Empty(t, out)
	require.Equal(t,
		"usage: theme ID must start with a lowercase letter and contain at most 64 lowercase letters, digits or hyphens\n",
		diagnostics)

	status, out, diagnostics = execute(t, "theme", "lint", "first.theme.json", "second.theme.json", "--json")
	require.Equal(t, 2, status)
	require.Empty(t, diagnostics)
	require.JSONEq(t, `{"error":{"code":"usage","message":"invalid command or arguments; see command help"}}`, out)
}

func TestThemeLintErrorKeepsItsJSON(t *testing.T) {
	requireNode(t)
	status, out, diagnostics := execute(t, "theme", "lint", "--json", writeLintFamily(t, "", `,"css":"not a token"`))
	require.Equal(t, 1, status)
	require.Empty(t, diagnostics)
	require.Contains(t, out, `"rule":"schema"`)
	require.NotContains(t, out, `"error":{`)
}

func TestVersionPrintsTheStampedVersion(t *testing.T) {
	previous := version
	t.Cleanup(func() { version = previous })
	version = "1.2.3"
	status, out, diagnostics := execute(t, "--version")
	require.Zero(t, status)
	require.Empty(t, diagnostics)
	require.Equal(t, "ov version 1.2.3\n", out)
}

func TestResolveVersion(t *testing.T) {
	module := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	require.Equal(t, "1.2.3", resolveVersion("1.2.3", module("v9.9.9"), true), "a stamped version wins")
	require.Equal(t, "v0.58.0", resolveVersion("", module("v0.58.0"), true), "a source build reports its module version")
	require.Equal(t, "(devel)", resolveVersion("", module("(devel)"), true))
	require.Equal(t, "unknown", resolveVersion("", module(""), true))
	require.Equal(t, "unknown", resolveVersion("", nil, false), "no build information")
}

func TestStampedBinaryReportsItsVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds the ov binary")
	}
	binary := filepath.Join(t.TempDir(), "ov")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-X main.version=9.8.7", "-o", binary, ".")
	build.Env = append(os.Environ(), "GOWORK=off")
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)
	got, err := exec.CommandContext(t.Context(), binary, "--version").Output()
	require.NoError(t, err)
	require.Equal(t, "ov version 9.8.7\n", string(got))
}
