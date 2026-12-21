package main

import (
	"bytes"
	"errors"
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
		require.Regexp(t, `(?m)^  agent\s+Author and check the agent pack of a plugin`, out)
		require.NotContains(t, out, "completion")
	}
}

func TestAgentGroupHelp(t *testing.T) {
	status, out, diagnostics := execute(t, "agent", "--help")
	require.Zero(t, status)
	require.Empty(t, diagnostics)
	for _, command := range []string{"new", "lint"} {
		require.Regexp(t, `(?m)^  `+command+`\s`, out)
	}
	require.Contains(t, out, "Exit status: 0 success, 1 invalid input, 2 command usage, 5 tool or I/O failure.")
}

// An agent pack that ov agent new writes passes ov agent lint, and a broken one exits 1 with its findings.
func TestAgentNewThenLint(t *testing.T) {
	t.Chdir(t.TempDir())
	status, out, diagnostics := execute(t, "agent", "new", "widgets")
	require.Zero(t, status, diagnostics)
	require.Equal(t, "Created \"widgets\".\n", out)

	status, out, diagnostics = execute(t, "agent", "lint", "widgets", "--json")
	require.Zero(t, status, diagnostics)
	require.JSONEq(t, `{"findings":[]}`, out)

	instructions := filepath.Join("widgets", "agent", "instructions.md")
	require.NoError(t, os.WriteFile(instructions, []byte("## Too big a heading\n"), 0o600))
	status, out, diagnostics = execute(t, "agent", "lint", "widgets")
	require.Equal(t, 1, status)
	require.Empty(t, diagnostics)
	require.Equal(t, "agent/instructions.md:1: heading: a heading above level 3; use ### or lower\n", out)

	status, out, diagnostics = execute(t, "agent", "lint", "no-such-folder", "--json")
	require.Equal(t, 5, status)
	require.Empty(t, diagnostics)
	require.JSONEq(t, `{"error":{"code":"agent_lint_failed","message":"the plugin folder cannot be opened"}}`, out)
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

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

// A write that fails is a tool failure (exit 5): cobra reports it as a usage error for --version and drops it for help.
func TestFailedOutputWriteIsAToolFailure(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"--help"}, {}, {"help", "theme"}, {"theme", "--help"}, {"theme"}} {
		var diagnostics bytes.Buffer
		require.Equal(t, 5, run(t.Context(), args, failingWriter{}, &diagnostics), "%v", args)
	}
	var out bytes.Buffer
	require.Equal(t, 5, run(t.Context(), []string{"no-such-group"}, &out, failingWriter{}), "a failed diagnostic write")
	status := run(t.Context(), []string{"no-such-group", "--json"}, failingWriter{}, &out)
	require.Equal(t, 5, status, "a failed error object")
}

func TestHelpCommandShowsAThemeCommand(t *testing.T) {
	status, out, diagnostics := execute(t, "help", "theme", "lint")
	require.Zero(t, status)
	require.Empty(t, diagnostics)
	require.Contains(t, out, "ov theme lint [path]")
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
