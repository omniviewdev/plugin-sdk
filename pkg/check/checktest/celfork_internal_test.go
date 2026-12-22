package checktest

import (
	"runtime/debug"
	"strings"
	"testing"
)

// The package's own test binary is built as the go.mod of this module says.
func TestThisBuildUsesTheFork(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if problem := forkProblem(info, ok); problem != "" {
		t.Error(problem)
	}
}

func TestABuildWithoutTheForkIsRefused(t *testing.T) {
	upstream := &debug.Module{Path: "cel.dev/cel-go", Version: "v0.33.1"}
	older := &debug.Module{
		Path: "cel.dev/cel-go", Version: "v0.33.1",
		Replace: &debug.Module{Path: "github.com/omniviewdev/cel-go", Version: "v0.33.0"},
	}
	want := "replace cel.dev/cel-go => github.com/omniviewdev/cel-go v0.33.2-0.20261028172556-d7bb038d8c7b"
	for name, info := range map[string]*debug.BuildInfo{
		"upstream":    {Deps: []*debug.Module{upstream}},
		"another one": {Deps: []*debug.Module{older}},
		"no list":     {Deps: nil},
	} {
		if problem := forkProblem(info, true); !strings.Contains(problem, want) || strings.Contains(problem, "\n") {
			t.Errorf("%s: %q", name, problem)
		}
	}
	if forkProblem(nil, false) == "" {
		t.Error("no build information passed")
	}
}
