package signals_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const module = "github.com/omniviewdev/plugin-sdk/"

// goList runs `go list` in the package's directory and returns the lines that it prints. It lists what the package's
// own files import and what they depend on, and never the imports of any test file: a test of another package may
// import what this one must not, as the external test of pkg/signals/unit imports the finite metric package on purpose.
func goList(t *testing.T, args ...string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	require.NoError(t, err, "go list")
	return strings.Fields(string(out))
}

// The frame is the one data shape of the signals, and it must not depend on what the signals replace: the finite metric
// types and the two log packages are deleted after the old app is removed, and a frame that imported one could not be.
func TestTheFrameImportsOnlyWhatItMust(t *testing.T) {
	allowed := map[string]bool{
		module + "pkg/severity":     true,
		module + "pkg/signals/unit": true,
		module + "pkg/resource/v2":  true,
		// The table of wire versions, which holds the version of the frame. It imports only the standard library.
		module + "pkg/contract": true,
		// The grammar of the type of a target. It imports only the standard library.
		module + "pkg/typeselect": true,
		// The shapes of a credential, which the settings of a provider refuse. It imports only the standard library.
		module + "internal/credentialshape": true,
		// The wire: the messages of the frame, and the messages of the resource identity that a subject is made of.
		module + "proto/v1/signals":  true,
		module + "proto/resource/v2": true,
	}
	for _, path := range goList(t, "-f", `{{join .Imports "\n"}}`, ".") {
		firstElement, _, _ := strings.Cut(path, "/")
		standard := !strings.Contains(firstElement, ".")
		require.True(t, standard || allowed[path],
			"%s is imported, and it is neither the standard library nor one of the packages that a frame may use", path)
	}
}

func TestTheFrameDoesNotDependOnWhatTheSignalsReplace(t *testing.T) {
	forbidden := []string{
		module + "pkg/v1/metric",
		module + "pkg/v2/logs",
		module + "pkg/v1/logs",
	}
	dependencies := goList(t, "-deps", "-f", "{{.ImportPath}}", ".")
	require.Contains(t, dependencies, module+"pkg/signals", "go list lists the package itself")
	require.Contains(t, dependencies, module+"pkg/resource/v2", "and what a frame uses")
	for _, path := range forbidden {
		require.NotContains(t, dependencies, path,
			"%s must not be a dependency of a frame, directly or through another package", path)
	}
}
