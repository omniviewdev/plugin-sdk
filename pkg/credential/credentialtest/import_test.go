package credentialtest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A hang guard for the subprocess, not a verdict: a healthy listing is quick.
const hangGuard = 2 * time.Minute

// How long to wait for the pipes after the deadline killed the go command.
const waitDelay = 10 * time.Second

// goListDeps lists the dependencies of packages. A listing which ran out of time is reported as that, and
// any other failure with what the go command printed, so neither is mistaken for the other. Standard output
// stays apart from standard error: only it is matched against the dependencies.
func goListDeps(ctx context.Context, packages ...string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "go", append([]string{"list", "-deps"}, packages...)...)
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	cmd.WaitDelay = waitDelay // A killed go command can leave its child holding the pipes.
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("go list did not finish: %w", ctxErr)
		}
		return nil, fmt.Errorf("go list failed: %w\n%s", err, stderr.Bytes())
	}
	return strings.Fields(stdout.String()), nil
}

// Check the deployed graph, not the test graph of a binary which imports the
// harness intentionally. Neither SDK authors nor HTTP consumers link test support.
func TestProductionImportGraphExcludesHarness(t *testing.T) {
	const module = "github.com/omniviewdev/plugin-sdk/"
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	deps, err := goListDeps(ctx, module+"pkg/credential", module+"pkg/credential/credentialhttp", module+"pkg/sdk")
	if err != nil {
		t.Fatalf("could not list the production credential dependency graph: %v", err)
	}
	for _, dep := range deps {
		switch dep {
		case module + "pkg/credential/credentialtest", module + "pkg/credential/internal/testbroker":
			t.Fatalf("production credential import links test support: %s", dep)
		}
	}
}

// A listing which ran out of time and one which failed to resolve its dependencies are different problems,
// and the failure carries the go command's own explanation.
func TestGoListFailureIsNotReportedAsATimeoutNorTheOtherWayAround(t *testing.T) {
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := goListDeps(expired, "fmt"); !errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(err.Error(), "go list failed") {
		t.Fatalf("a listing which ran out of time was not reported as a timeout: %v", err)
	}
	_, err := goListDeps(t.Context(), "github.com/omniviewdev/plugin-sdk/pkg/credential/nosuchpackage")
	if err == nil || errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "go list failed") || !strings.Contains(err.Error(), "nosuchpackage") {
		t.Fatalf("a failed listing was not reported with the go command's own message: %v", err)
	}
}
