package promql_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const module = "github.com/omniviewdev/plugin-sdk/"

// goList runs `go list` in the package's directory and returns the lines that it prints. It lists what the package's
// own files import and what they depend on, and never the imports of a test file.
func goList(t *testing.T, args ...string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	require.NoError(t, err, "go list")
	return strings.Fields(string(out))
}

// The decoder is a part of a provider that reads Prometheus: it turns a body into frames, and it brings in no client
// library, no wire and no package that the signals replace.
func TestThePrometheusDecoderImportsOnlyWhatItMust(t *testing.T) {
	allowed := map[string]bool{
		module + "pkg/signals":      true,
		module + "pkg/signals/unit": true,
	}
	for _, path := range goList(t, "-f", `{{join .Imports "\n"}}`, ".") {
		firstElement, _, _ := strings.Cut(path, "/")
		standard := !strings.Contains(firstElement, ".")
		require.True(t, standard || allowed[path],
			"%s is imported, and it is neither the standard library nor one of the packages that the decoder may use", path)
	}
}

func TestThePrometheusDecoderDoesNotDependOnWhatTheSignalsReplace(t *testing.T) {
	dependencies := goList(t, "-deps", "-f", "{{.ImportPath}}", ".")
	require.Contains(t, dependencies, module+"pkg/signals", "go list lists what the decoder uses")
	for _, path := range []string{
		module + "pkg/v1/metric",
		module + "pkg/v2/logs",
		module + "pkg/v1/logs",
	} {
		require.NotContains(t, dependencies, path,
			"%s must not be a dependency of the decoder, directly or through another package", path)
	}
	for _, path := range dependencies {
		require.NotContains(t, path, "prometheus", "no Prometheus library is a dependency of the decoder")
	}
}
