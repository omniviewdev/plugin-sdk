package pack_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

const fixtureMain = `package main

import "github.com/omniviewdev/plugin-sdk/pkg/sdk"

func main() {
	sdk.NewPlugin(sdk.PluginOpts{ID: "built-fixture"}).Serve()
}
`

// sourceModule is a plugin's source module that builds against this checkout of the SDK, with the module versions this
// checkout already has, so that nothing is downloaded.
func sourceModule(t *testing.T) string {
	t.Helper()
	sdk, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	mod, err := os.ReadFile(filepath.Join(sdk, "go.mod"))
	require.NoError(t, err)
	sum, err := os.ReadFile(filepath.Join(sdk, "go.sum"))
	require.NoError(t, err)
	const sdkModule = "github.com/omniviewdev/plugin-sdk"
	text := strings.Replace(string(mod), "module "+sdkModule, "module example.com/fixture", 1) +
		"\nrequire " + sdkModule + " v0.0.0\n\nreplace " + sdkModule + " => " + strconv.Quote(sdk) + "\n"
	dir := t.TempDir()
	put(t, dir, "go.mod", text)
	put(t, dir, "go.sum", string(sum))
	put(t, dir, "main.go", fixtureMain)
	put(t, dir, "plugin.yaml", "id: built-fixture\nversion: 1.0.0\nname: Built\ncapabilities: [settings]\n")
	return dir
}

// The real tools agree: a binary that Go built is read, described and packed, and its facts pass the SDK's own index.
func TestABuiltPluginIsPacked(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a plugin")
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	dir := sourceModule(t)
	binary := filepath.Join(dir, "bin", hostPlatform, pack.BinaryName(hostPlatform))
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".")
	build.Dir = dir
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))

	described, err := pack.Describe(t.Context(), pack.Options{Dir: dir}, binary)
	require.NoError(t, err)
	got, err := contract.ParseDescribe(described)
	require.NoError(t, err)
	require.Equal(t, []string{"settings"}, got.Capabilities)

	opts := pack.Options{Dir: dir, Binaries: filepath.Join(dir, "bin"), Out: filepath.Join(dir, "dist")}
	result, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	require.Len(t, result.Written, 1)
	facts := factsOf(t, result.Written[0])
	require.Equal(t, "(devel)", facts.Built.SDK)
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	require.Equal(t, contract.VerifyPass, contract.Check(facts, index).Verdict)
}
