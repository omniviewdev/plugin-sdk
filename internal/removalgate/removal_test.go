package removalgate_test

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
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
// A gate scans every Go file of the module except this one, which spells each
// pattern out.
type removalGate struct {
	name string
	// phase is the phase (a tool catalog TC or a compatibility K) that deletes what the gate forbids, and so turns it on.
	phase   string
	on      bool
	pattern *regexp.Regexp
	// found is a line the pattern must match and clean one it must not: they keep a gate that is still off from rotting.
	found, clean string
}

const removalTestFile = "internal/removalgate/removal_test.go"

//nolint:exhaustruct // A table: each row names what it forbids.
func removalGates() []removalGate {
	return []removalGate{
		{
			name: "no pkg/v1/tools package", phase: "TC1",
			pattern: regexp.MustCompile(`pkg/v1/tools\b`),
			found:   `sdktools "github.com/omniviewdev/plugin-sdk/pkg/v1/tools"`,
			clean:   `"github.com/omniviewdev/plugin-sdk/pkg/action"`,
		},
		{
			name: "no capability.Tools", phase: "TC1",
			pattern: regexp.MustCompile(`\bTools\s+Capability\s*=|\bcapability\.Tools\b`),
			found:   `Tools Capability = "tools"`, clean: `Resource Capability = "resource"`,
		},
		{
			name: "no PluginMeta.GenerateHandshakeConfig", phase: "K1", on: true,
			pattern: regexp.MustCompile(`\bGenerateHandshakeConfig\b`),
			found:   `handshake := meta.GenerateHandshakeConfig()`, clean: `handshake := sdk.HandshakeConfig(id)`,
		},
	}
}

func skippedDirs() map[string]bool {
	return map[string]bool{".git": true, "node_modules": true}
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

// scanGate lists, as "path:line: text", every line of the module's Go files that the gate's pattern matches.
func scanGate(tb testing.TB, root string, gate removalGate) []string {
	tb.Helper()
	var hits []string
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
		if filepath.Ext(path) != ".go" || relative == removalTestFile {
			return nil
		}
		hits = append(hits, scanFile(tb, path, relative, gate.pattern)...)
		return nil
	})
	require.NoError(tb, walkErr)
	return hits
}

func scanFile(tb testing.TB, path, relative string, pattern *regexp.Regexp) []string {
	tb.Helper()
	file, err := os.Open(path)
	require.NoError(tb, err)
	defer func() { require.NoError(tb, file.Close()) }()
	var hits []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for line := 1; scanner.Scan(); line++ {
		if pattern.MatchString(scanner.Text()) {
			hits = append(hits, relative+":"+strconv.Itoa(line)+": "+strings.TrimSpace(scanner.Text()))
		}
	}
	require.NoError(tb, scanner.Err())
	return hits
}

// The gates that are on pass over the module. While every gate is off the
// tree is not read at all.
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
	root := moduleRoot(t)
	for _, gate := range on {
		t.Run(gate.name, func(t *testing.T) {
			require.Empty(t, scanGate(t, root, gate), "deleted in %s and must not come back", gate.phase)
		})
	}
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
