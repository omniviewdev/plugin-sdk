package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// scriptRepo makes a clean git repository that holds a copy of scripts/release-ov.sh, so the script finds its own
// root there. It returns the repository and the path of the script.
func scriptRepo(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the release script is a POSIX shell script")
	}
	source, err := os.ReadFile(filepath.Join("..", "release-ov.sh"))
	require.NoError(t, err)
	repo := t.TempDir()
	script := writeFile(t, repo, "scripts/release-ov.sh", string(source))
	writeFile(t, repo, "LICENSE", "license\n")
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "x"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repo
		output, runErr := cmd.CombinedOutput()
		require.NoError(t, runErr, "%s", output)
	}
	return repo, script
}

// scriptEnv is the environment of a script run with the Go variables the script defaults removed.
func scriptEnv(extra ...string) []string {
	var env []string
	for _, entry := range os.Environ() {
		switch {
		case strings.HasPrefix(entry, "GOFLAGS="), strings.HasPrefix(entry, "GOPROXY="),
			strings.HasPrefix(entry, "GOTOOLCHAIN="), strings.HasPrefix(entry, "GOWORK="),
			strings.HasPrefix(entry, "CGO_ENABLED="), strings.HasPrefix(entry, "OV_RELEASE_"),
			strings.HasPrefix(entry, "SOURCE_DATE_EPOCH="):
		default:
			env = append(env, entry)
		}
	}
	return append(env, extra...)
}

func runScript(t *testing.T, script string, env []string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", append([]string{script}, args...)...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(output)
	}
	var exited *exec.ExitError
	require.ErrorAs(t, err, &exited, "%s", output)
	return exited.ExitCode(), string(output)
}

func TestScriptRefusesADirtyTree(t *testing.T) {
	repo, script := scriptRepo(t)
	out := filepath.Join(t.TempDir(), "dist")
	env := scriptEnv("OV_RELEASE_TARGETS=linux/amd64")

	writeFile(t, repo, "untracked.txt", "x")
	status, output := runScript(t, script, env, "1.2.3", out)
	require.Equal(t, 1, status, "an untracked file is a dirty tree: %s", output)
	require.Contains(t, output, "uncommitted changes")
	require.NoDirExists(t, out)

	require.NoError(t, os.Remove(filepath.Join(repo, "untracked.txt")))
	writeFile(t, repo, "LICENSE", "edited\n")
	status, output = runScript(t, script, env, "1.2.3", out)
	require.Equal(t, 1, status, "a modified file is a dirty tree: %s", output)
	require.NoDirExists(t, out)
}

func TestScriptRefusesUnsupportedTargetsBeforeTouchingTheDisk(t *testing.T) {
	repo, script := scriptRepo(t)
	parent := t.TempDir()
	out := filepath.Join(parent, "dist")
	for _, targets := range []string{
		"linux/amd64 ../escape/arm64",
		"linux/amd64 linux/../../escape",
		"*",
		"linux/*",
		"plan9/amd64",
		"linux/386",
		"linux/amd64 linux/amd64",
		"linux",
	} {
		t.Run(targets, func(t *testing.T) {
			status, output := runScript(t, script, scriptEnv("OV_RELEASE_TARGETS="+targets), "1.2.3", out)
			require.Equal(t, 2, status, output)
			require.Contains(t, output, "unsupported target")
			require.NoDirExists(t, out)
			entries, err := os.ReadDir(parent)
			require.NoError(t, err)
			require.Empty(t, entries, "nothing is created beside the output")
		})
	}
	// The globs above must not have expanded in the repository either.
	entries, err := os.ReadDir(repo)
	require.NoError(t, err)
	require.Len(t, entries, 3, ".git, LICENSE and scripts")
}

// TestScriptExplainsAMissingModule runs the real go with an empty module cache and no network, as a release machine
// that has not downloaded the modules would. The person gets the instruction, not only the toolchain's error.
func TestScriptExplainsAMissingModule(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs go build")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the release script is a POSIX shell script")
	}
	out := filepath.Join(t.TempDir(), "dist")
	env := scriptEnv("OV_RELEASE_ALLOW_DIRTY=1", "OV_RELEASE_TARGETS=linux/amd64", "SOURCE_DATE_EPOCH=1767225600",
		"GOMODCACHE="+t.TempDir(), "GOFLAGS=-mod=readonly -modcacherw")
	status, output := runScript(t, filepath.Join("..", "release-ov.sh"), env, "1.2.3", out)
	require.Equal(t, 1, status, output)
	require.Contains(t, output, "module lookup disabled", "the toolchain's own error is still shown")
	require.Contains(t, output, "release-ov: the build needs modules that are not in the module cache")
	require.Contains(t, output, "run `go mod download` first")
	require.Contains(t, output, "set GOPROXY")
	require.NoDirExists(t, filepath.Join(out, "ov_1.2.3_linux_amd64.tar.gz"))
	entries, err := os.ReadDir(out)
	require.NoError(t, err)
	require.Empty(t, entries, "a failed build leaves no archive")
}

// TestScriptDoesNotBlameModulesForOtherFailures keeps the hint for the failure it describes.
func TestScriptDoesNotBlameModulesForOtherFailures(t *testing.T) {
	_, script := scriptRepo(t)
	shim := t.TempDir()
	writeFile(t, shim, "go", "#!/bin/sh\necho 'main.go:1:1: syntax error' >&2\nexit 1\n")
	require.NoError(t, os.Chmod(filepath.Join(shim, "go"), 0o700))
	env := scriptEnv("PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"),
		"OV_RELEASE_TARGETS=linux/amd64", "SOURCE_DATE_EPOCH=1767225600")
	status, output := runScript(t, script, env, "1.2.3", filepath.Join(t.TempDir(), "dist"))
	require.Equal(t, 1, status, output)
	require.Contains(t, output, "syntax error")
	require.NotContains(t, output, "module cache")
}

// TestScriptBuildsOffline records how the script calls go: no VCS stamp, no network, no toolchain download.
func TestScriptBuildsOffline(t *testing.T) {
	_, script := scriptRepo(t)
	shim := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls.log")
	writeFile(t, shim, "go", "#!/bin/sh\nprintf '%s|%s|%s|%s|%s|%s\\n' \"$GOFLAGS\" \"$GOPROXY\" \"$GOTOOLCHAIN\" "+
		"\"$GOWORK\" \"$CGO_ENABLED\" \"$*\" >> \"$SHIM_LOG\"\n")
	require.NoError(t, os.Chmod(filepath.Join(shim, "go"), 0o700))
	base := []string{"PATH=" + shim + string(os.PathListSeparator) + os.Getenv("PATH"), "SHIM_LOG=" + log,
		"OV_RELEASE_TARGETS=linux/amd64", "SOURCE_DATE_EPOCH=1767225600"}

	status, output := runScript(t, script, scriptEnv(base...), "v1.2.3", filepath.Join(t.TempDir(), "dist"))
	require.Zero(t, status, output)
	data, err := os.ReadFile(log)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	require.Len(t, lines, 2, "one build and one pack")
	for _, line := range lines {
		require.True(t, strings.HasPrefix(line, "-mod=readonly|off|local|off|0|"), line)
	}
	require.Contains(t, lines[0], " -buildvcs=false ")
	require.Contains(t, lines[0], " -trimpath ")
	require.Contains(t, lines[0], "-X main.version=1.2.3")

	// An explicit setting is the caller's choice: the script defaults only what is unset.
	require.NoError(t, os.Remove(log))
	explicit := slices.Concat(base, []string{"GOPROXY=https://proxy.example.com", "GOTOOLCHAIN=auto"})
	status, output = runScript(t, script, scriptEnv(explicit...), "1.2.3", filepath.Join(t.TempDir(), "dist"))
	require.Zero(t, status, output)
	data, err = os.ReadFile(log)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(data), "-mod=readonly|https://proxy.example.com|auto|"), string(data))
}
