package credentialtest_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A hang guard for the subprocess, not a verdict: a healthy listing is quick.
const hangGuard = 2 * time.Minute

// How long to wait for the pipes after the deadline killed the go command.
const waitDelay = 10 * time.Second

// Check the deployed graph, not the test graph of a binary which imports the
// harness intentionally. Neither SDK authors nor HTTP consumers link test support.
func TestProductionImportGraphExcludesHarness(t *testing.T) {
	const module = "github.com/omniviewdev/plugin-sdk/"
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "list", "-deps",
		module+"pkg/credential", module+"pkg/credential/credentialhttp", module+"pkg/sdk")
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	cmd.WaitDelay = waitDelay // A killed go command can leave its child holding the pipes.
	deps, err := cmd.Output()
	if err != nil {
		t.Fatal("could not list the production credential dependency graph")
	}
	for dep := range strings.FieldsSeq(string(deps)) {
		switch dep {
		case module + "pkg/credential/credentialtest", module + "pkg/credential/internal/testbroker":
			t.Fatalf("production credential import links test support: %s", dep)
		}
	}
}
