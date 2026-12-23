package signalsplugin_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const module = "github.com/omniviewdev/plugin-sdk/"

// goList runs `go list` in the package's directory and returns the lines that it prints, for the package's own files
// and never for its tests.
func goList(t *testing.T, args ...string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	require.NoError(t, err, "go list")
	return strings.Fields(string(out))
}

// The glue reaches the frame, the wire and the plugin runtime, and nothing that the signals replace.
func TestTheGlueImportsOnlyWhatItMust(t *testing.T) {
	allowed := map[string]bool{
		module + "pkg/signals":                            true,
		module + "pkg/sdk":                                true,
		module + "pkg/types/capability":                   true,
		module + "pkg/resource/v2":                        true,
		module + "pkg/credential":                         true, // the origins that a slot is pinned to
		module + "pkg/types":                              true, // the connection that the registry admits
		module + "proto/v1/signals":                       true,
		module + "internal/traceprop":                     true,
		module + "log":                                    true, // a provider's panic is logged by its type and frames
		module + "pkg/telemetry":                          true,
		"go.opentelemetry.io/otel/trace":                  true,
		"github.com/hashicorp/go-plugin":                  true,
		"google.golang.org/grpc":                          true,
		"google.golang.org/grpc/codes":                    true,
		"google.golang.org/grpc/connectivity":             true, // whether the peer that was heard is the one reached
		"google.golang.org/grpc/status":                   true,
		"google.golang.org/grpc/encoding":                 true,
		"google.golang.org/grpc/mem":                      true,
		"google.golang.org/protobuf/proto":                true,
		"google.golang.org/protobuf/reflect/protoreflect": true,
		"google.golang.org/protobuf/runtime/protoiface":   true,
		"google.golang.org/protobuf/types/known/emptypb":  true,
	}
	for _, path := range goList(t, "-f", `{{join .Imports "\n"}}`, ".") {
		firstElement, _, _ := strings.Cut(path, "/")
		standard := !strings.Contains(firstElement, ".")
		require.True(t, standard || allowed[path], "%s is imported, and the glue may not import it", path)
	}
}

func TestTheGlueDoesNotDependOnWhatTheSignalsReplace(t *testing.T) {
	dependencies := goList(t, "-deps", "-f", "{{.ImportPath}}", ".")
	require.Contains(t, dependencies, module+"pkg/signals/plugin", "go list lists the package itself")
	for _, path := range []string{module + "pkg/v1/metric", module + "pkg/v2/logs", module + "pkg/v1/logs"} {
		require.NotContains(t, dependencies, path, "%s must not be a dependency of the glue", path)
	}
}
