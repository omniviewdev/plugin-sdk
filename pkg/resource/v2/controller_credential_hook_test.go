package resourcev2 //nolint:testpackage // Inspect the private registry lock and installed provider.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/credentialgen"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

type hookContextKey struct{}

var errHookMapped = errors.New("mapped start error")

type hookProvider struct {
	mu        sync.Mutex
	snapshots []string
	retired   []string
	mapped    []error
}

func (p *hookProvider) SnapshotCredentialSources(
	_ context.Context, id string,
) func(context.Context, time.Time) context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snapshots = append(p.snapshots, id)
	return func(ctx context.Context, _ time.Time) context.Context {
		return context.WithValue(ctx, hookContextKey{}, id)
	}
}

func (p *hookProvider) RetireCredentialSources(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.retired = append(p.retired, id)
}

func (p *hookProvider) CredentialStartError(err error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mapped = append(p.mapped, err)
	return errHookMapped
}

func TestCredentialHookNeedsManagedClients(t *testing.T) {
	c := newTestController(t, controllerConfig())
	if publish := credentialgen.Bind(c, &hookProvider{}); publish != nil {
		t.Fatal("a controller without managed clients installed the credential hook")
	}
	if c.credentials != nil {
		t.Fatal("a controller without managed clients retained a provider")
	}
	if publish := credentialgen.Bind(struct{}{}, &hookProvider{}); publish != nil {
		t.Fatal("a value without a hook slot returned a publisher")
	}
}

func TestCredentialHookPublisherSharesRegistryLock(t *testing.T) {
	cfg := controllerConfig()
	cfg.Lifecycle = controllerLifecycle(new(atomic.Int32))
	c := newTestController(t, cfg)
	provider := &hookProvider{}
	publish := credentialgen.Bind(c, provider)
	if publish == nil || c.credentials != provider {
		t.Fatal("managed controller did not install the hook")
	}

	ran := false
	if publish("explicit", func() { ran = true }) || ran {
		t.Fatal("published for a connection that is not configured")
	}
	if _, err := c.LoadConnections(context.Background()); err != nil {
		t.Fatal(err)
	}
	locked := false
	if !publish("explicit", func() {
		ran = true
		if c.mu.TryLock() {
			c.mu.Unlock()
			return
		}
		locked = true
	}) || !ran {
		t.Fatal("did not publish for a configured connection")
	}
	if !locked {
		t.Fatal("publish ran outside the registry lock")
	}
	if !c.mu.TryLock() {
		t.Fatal("publish left the registry lock held")
	}
	c.mu.Unlock()

	if again := credentialgen.Bind(c, nil); again != nil || c.credentials != nil {
		t.Fatal("binding nil did not uninstall the hook")
	}
}

func TestCredentialHookSnapshotsContextAndMapsStartErrors(t *testing.T) {
	cfg := controllerConfig()
	var seen sync.Map
	lifecycle := controllerLifecycle(new(atomic.Int32))
	create := lifecycle.CreateClient
	lifecycle.CreateClient = func(ctx context.Context, connection types.Connection) (*string, error) {
		seen.Store(connection.ID, ctx.Value(hookContextKey{}))
		if connection.ID == "other" {
			return nil, errors.New("native failure")
		}
		return create(ctx, connection)
	}
	cfg.Lifecycle = lifecycle
	c := newTestController(t, cfg)
	provider := &hookProvider{}
	if credentialgen.Bind(c, provider) == nil {
		t.Fatal("managed controller did not install the hook")
	}
	if _, err := c.LoadConnections(context.Background()); err != nil {
		t.Fatal(err)
	}

	if _, err := c.StartConnection(context.Background(), "explicit"); err != nil {
		t.Fatal(err)
	}
	if got, _ := seen.Load("explicit"); got != "explicit" {
		t.Fatalf("CreateClient context carried %v, want the snapshot for its own connection", got)
	}
	_, err := c.StartConnection(context.Background(), "other")
	if err == nil || !errors.Is(err, errHookMapped) {
		t.Fatalf("start error = %v, want the provider's mapping", err)
	}

	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.snapshots) != 2 || len(provider.mapped) != 1 {
		t.Fatalf("snapshots = %v, mapped = %v, want one snapshot per generation and one mapped failure",
			provider.snapshots, provider.mapped)
	}
}

func TestCredentialHookRetiresOnClose(t *testing.T) {
	cfg := controllerConfig()
	cfg.Lifecycle = controllerLifecycle(new(atomic.Int32))
	c, err := NewController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	provider := &hookProvider{}
	if credentialgen.Bind(c, provider) == nil {
		t.Fatal("managed controller did not install the hook")
	}
	if _, err = c.LoadConnections(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.retired) != 2 {
		t.Fatalf("retired = %v, want every configured connection", provider.retired)
	}
}

// A controller reached through a wrapper that embeds it is bound as the controller is.
func TestCredentialHookBindsThroughAnEmbeddingWrapper(t *testing.T) {
	cfg := controllerConfig()
	cfg.Lifecycle = controllerLifecycle(new(atomic.Int32))
	c := newTestController(t, cfg)
	wrapper := struct{ *Controller[string] }{c}
	provider := &hookProvider{}
	if credentialgen.Bind(wrapper, provider) == nil || c.credentials != provider {
		t.Fatal("a wrapper embedding the controller did not bind its hook")
	}
}
