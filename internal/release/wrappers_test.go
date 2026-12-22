package release_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The two scripts are thin: they build the checker and run it, and say nothing that a shell could misread. Each is
// executable, stops on the first error and an unset variable, quotes what it expands, and has no eval, no pipe to a
// shell, no curl and no secret.
func TestTheWrappersAreDefensive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the wrappers are bash scripts")
	}
	for _, name := range []string{"release.sh", "proto-check.sh"} {
		path := filepath.Join("..", "..", "hack", name)
		info, err := os.Stat(path)
		require.NoError(t, err, name)
		require.NotZero(t, info.Mode()&0o111, "%s is executable", name)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		text := string(data)
		require.True(t, strings.HasPrefix(text, "#!/usr/bin/env bash\n"), name)
		require.Contains(t, text, "\nset -euo pipefail\n", name)
		require.Contains(t, text, `"$@"`, name)
		forbidden := []string{"eval ", "| sh", "| bash", "curl", "wget", "TOKEN", "git push", "git tag", "git commit"}
		for _, word := range forbidden {
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "#") {
					continue
				}
				require.NotContains(t, line, word, "%s: %s", name, line)
			}
		}
	}
}
