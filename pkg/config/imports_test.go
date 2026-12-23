package config_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// allowedImports is every non-standard-library package that pkg/config may
// reach, directly or through another package. A new entry is a decision about
// what every tool that reads a manifest carries.
func allowedImports() map[string]bool {
	return map[string]bool{
		"gopkg.in/yaml.v3": true,
		"github.com/omniviewdev/plugin-sdk/pkg/config":              true,
		"github.com/omniviewdev/plugin-sdk/internal/manifestschema": true,
		"github.com/omniviewdev/plugin-sdk/pkg/ident":               true,
		"github.com/omniviewdev/plugin-sdk/pkg/theme":               true,
		"github.com/omniviewdev/plugin-sdk/pkg/typeselect":          true,
		"github.com/omniviewdev/plugin-sdk/pkg/types/capability":    true,
	}
}

// The manifest type is the one any tool reads a manifest with, so what it
// imports is part of its contract: the standard library, the YAML decoder and
// the packages of allowedImports. A process protocol or an RPC stack in that
// list makes every tool that reads a manifest carry it.
func TestConfigImportsOnlyTheAllowedPackages(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	cmd.Env = append(cmd.Environ(), "GOWORK=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, stderr.String())

	allowed := allowedImports()
	var foreign []string
	for _, path := range strings.Fields(string(out)) {
		if !allowed[path] {
			foreign = append(foreign, path)
		}
	}
	require.Empty(t, foreign, "pkg/config must import only the standard library and the packages of allowedImports")
}
