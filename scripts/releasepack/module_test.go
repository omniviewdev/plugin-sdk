package main

// ov is a module of its own, cmd/ov/go.mod. `go install .../cmd/ov@<version>` refuses a module with a replace or an
// exclude directive, and the SDK's own go.mod needs replace directives for its forks. In this tree a workspace of the
// two modules builds and tests ov with the SDK as it is here.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	sdkModule = "github.com/omniviewdev/plugin-sdk"
	ovModule  = sdkModule + "/cmd/ov"
)

func sdkRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	return root
}

func goTool(t *testing.T, dir, workspace string, args ...string) []byte {
	t.Helper()
	command := exec.CommandContext(t.Context(), "go", args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK="+workspace, "GOFLAGS=")
	out, err := command.CombinedOutput()
	require.NoError(t, err, "go %v: %s", args, out)
	return out
}

func TestOvModuleCanBeInstalled(t *testing.T) {
	var module struct {
		Module struct {
			Path string `json:"Path"`
		} `json:"Module"`
		Replace []any `json:"Replace"`
		Exclude []any `json:"Exclude"`
	}
	declared := goTool(t, filepath.Join(sdkRoot(t), "cmd", "ov"), "off", "mod", "edit", "-json")
	require.NoError(t, json.Unmarshal(declared, &module))
	require.Equal(t, ovModule, module.Module.Path)
	require.Empty(t, module.Replace, "go install refuses a module with a replace directive")
	require.Empty(t, module.Exclude, "go install refuses a module with an exclude directive")
}

// An installed ov is built with the upstream modules, not with the forks: replace directives of the SDK do not reach a
// module that requires it. So ov takes no package that needs a fork.
func TestOvBuildsWithoutTheForksOfTheSDK(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds ov")
	}
	root, stage := sdkRoot(t), t.TempDir()
	for from, to := range map[string]string{filepath.Join("cmd", "ov", "go.mod"): "up.mod", "go.sum": "up.sum"} {
		data, err := os.ReadFile(filepath.Join(root, from))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(stage, to), data, 0o600))
	}
	modfile := filepath.Join(stage, "up.mod")
	goTool(t, root, "off", "mod", "edit", "-replace="+sdkModule+"="+root, modfile)
	goTool(t, filepath.Join(root, "cmd", "ov"), "off", "build", "-modfile="+modfile, "-mod=mod", "-o", os.DevNull, ".")
}

// `go test ./...` of the SDK does not enter another module, so the tests of ov run from here.
func TestOvAgainstThisTree(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: tests ov")
	}
	root := sdkRoot(t)
	workspace := filepath.Join(t.TempDir(), "go.work")
	goTool(t, filepath.Dir(workspace), workspace, "work", "init", root, filepath.Join(root, "cmd", "ov"))
	goTool(t, root, workspace, "test", "-count=1", ovModule)
}
