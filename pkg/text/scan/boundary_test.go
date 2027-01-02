package scan_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The text core is what the host, the plugins and ov share, so it must not bring a source, a transport or a window with
// it.
func TestTheTextCoreImportsOnlyWhatItMust(t *testing.T) {
	const module = "github.com/omniviewdev/plugin-sdk/pkg/"
	cmd := exec.CommandContext(t.Context(), "go", "list", "-f", `{{join .Imports "\n"}}`, "../...")
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	require.NoError(t, err, "go list")
	paths := strings.Fields(string(out))
	require.Contains(t, paths, module+"severity")
	for _, path := range paths {
		first, _, _ := strings.Cut(path, "/")
		allowed := !strings.Contains(first, ".") || path == module+"severity" || strings.HasPrefix(path, module+"text/") ||
			path == "github.com/JohanLindvall/multiline/patterns"
		require.True(t, allowed, "%s is not for the text core", path)
	}
}
