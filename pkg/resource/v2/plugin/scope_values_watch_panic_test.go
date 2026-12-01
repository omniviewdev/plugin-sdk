package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

const (
	scopeWatchPanicChild = "OMNIVIEW_SCOPE_WATCH_PANIC_CHILD"
	// A panic value carries provider data, which must stay in the plugin.
	scopeWatchPanicValue = "provider state: token=abc123"
)

// scopeWatchPanicProvider changes once and then panics in its watch.
type scopeWatchPanicProvider struct{ qualifiedProvider }

func (*scopeWatchPanicProvider) ScopeValues(context.Context, resourcev2.AccessRoute, string) ([]string, error) {
	return []string{"north"}, nil
}

func (*scopeWatchPanicProvider) WatchScopeValues(
	_ context.Context,
	_ resourcev2.AccessRoute,
	_ string,
	changed func(),
) error {
	changed()
	panic(scopeWatchPanicValue)
}

// A provider's watch runs on a goroutine of its own, which no stream interceptor
// covers, so a panic in it ends the whole plugin process unless the handler turns it
// into the end of that watch. A process that dies is an exit status, and not the end
// of this run, only in a disposable child: the test binary serves the scenario below
// in one.
func TestScopeValuesWatchProviderPanicEndsTheWatchNotThePluginProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*scopeWatchGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestScopeValuesWatchPanicChild$")
	cmd.Env = append(os.Environ(), scopeWatchPanicChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if len(out) > 4<<10 {
			out = out[:4<<10]
		}
		t.Fatalf("a panic in a provider's scope watch did not end only that watch: %v\n%s", err, out)
	}
}

// TestScopeValuesWatchPanicChild is the disposable child of the test above, and does
// nothing in an ordinary run.
func TestScopeValuesWatchPanicChild(t *testing.T) {
	if os.Getenv(scopeWatchPanicChild) != "1" {
		return
	}
	c, route := scopeWatchPair(t, &scopeWatchPanicProvider{}, newScopeWatchHooks())
	accepted := acceptedCatalogContext(context.Background(), t, c, route)
	signals := 0
	err := c.WatchScopeValues(accepted, route, "zones", func() { signals++ })
	var typed *resourcev2.ResourceOperationError
	if !errors.As(err, &typed) || typed.Code != "INTERNAL" || typed.Message != "scope value watch failed" {
		t.Fatalf("the host was told %v, want INTERNAL: scope value watch failed", err)
	}
	if text := fmt.Sprint(err, typed.Err); strings.Contains(text, "abc123") {
		t.Fatalf("the panic value reached the host: %s", text)
	}
	if signals != 1 {
		t.Fatalf("the host was told %d times, want the change made before the panic", signals)
	}
	if values, err := c.ScopeValues(accepted, route, "zones"); err != nil || len(values) != 1 {
		t.Fatalf("the plugin did not serve after the panic: %v, %v", values, err)
	}
}
