package logs

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const module = "github.com/omniviewdev/plugin-sdk/"

// goList runs `go list` in the package's directory. It lists what the package's own files import and what they depend
// on, and never the imports of a test file.
func goList(t *testing.T, args ...string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	require.NoError(t, err, "go list")
	return strings.Fields(string(out))
}

// The port is written fresh beside logs v2 and the finite metric types, which are deleted after the old app is removed:
// it imports the frame, the severity scale and the resource identity, and nothing else of the SDK, and nothing that
// depends on what it replaces.
func TestThePortImportsOnlyWhatItMust(t *testing.T) {
	allowed := map[string]bool{
		module + "pkg/severity":    true,
		module + "pkg/signals":     true,
		module + "pkg/resource/v2": true,
	}
	for _, path := range goList(t, "-f", `{{join .Imports "\n"}}`, ".") {
		firstElement, _, _ := strings.Cut(path, "/")
		standard := !strings.Contains(firstElement, ".")
		require.True(t, standard || allowed[path],
			"%s is imported, and it is neither the standard library nor one of the packages that the port may use", path)
	}
}

func TestThePortDoesNotDependOnWhatItReplaces(t *testing.T) {
	dependencies := goList(t, "-deps", "-f", "{{.ImportPath}}", ".")
	require.Contains(t, dependencies, module+"pkg/signals")
	for _, path := range []string{module + "pkg/v1/metric", module + "pkg/v2/logs", module + "pkg/v1/logs"} {
		require.NotContains(t, dependencies, path, "%s must not be a dependency of the port, even through another", path)
	}
}
