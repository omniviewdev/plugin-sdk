package credential //nolint:testpackage // Inspect the private generation marker, wire lifetime and receipt fences.

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

const sourceConnection = "configured/profile"

type nativeConsumer struct {
	hook   context.Context
	source Source
	other  Source
	watch  ReplacementStream
}

func sourceController(
	t *testing.T,
	create func(context.Context) (*nativeConsumer, error),
	start func(context.Context, *nativeConsumer) error,
) *resourcev2.Controller[nativeConsumer] {
	t.Helper()
	lifecycle := &resourcev2.Lifecycle[nativeConsumer]{
		LoadConnections: func(ctx context.Context) ([]types.Connection, error) {
			if ctx.Value(generationSourcesKey{}) != nil {
				return nil, errors.New("discovery unexpectedly carries a source")
			}
			return []types.Connection{{ID: sourceConnection}}, nil
		},
		CreateClient:  func(ctx context.Context, _ types.Connection) (*nativeConsumer, error) { return create(ctx) },
		DestroyClient: func(context.Context, *nativeConsumer) error { return nil },
	}
	if start != nil {
		lifecycle.OnStart = func(ctx context.Context, _ types.Connection, n *nativeConsumer) error { return start(ctx, n) }
	}
	c, err := resourcev2.NewController(resourcev2.Config[nativeConsumer]{Lifecycle: lifecycle,
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{}, errors.New("credential bootstrap must not consult the catalog")
		}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	_, err = c.LoadConnections(t.Context())
	require.NoError(t, err)
	return c
}

func TestNonConsumerGenerationContextUnchanged(t *testing.T) {
	for _, name := range []string{"no-capability", "no-consumer-slots"} {
		t.Run(name, func(t *testing.T) {
			var hook context.Context
			c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
				hook = ctx
				return &nativeConsumer{}, nil
			}, func(ctx context.Context, _ *nativeConsumer) error {
				if ctx != hook {
					return errors.New("generation changed between hooks")
				}
				return nil
			})
			p := &sdk.Plugin{}
			sdk.RegisterResourcePlugin(p, c)
			if name == "no-consumer-slots" {
				opts := testOpts(timeutil.NewFakeClock())
				opts.Slots = nil
				m, err := NewManager(fixtureOwner, opts)
				require.NoError(t, err)
				p.RegisterCapability(PluginID, &Plugin{Impl: m})
				require.Nil(t, m.sources)
			}
			_, err := c.StartConnection(t.Context(), sourceConnection)
			require.NoError(t, err)
			require.Nil(t, hook.Value(generationSourcesKey{}))
			require.Equal(t, "*resourcev2.acquisitionContext", fmt.Sprintf("%T", hook), "no credential context wrapper")
			session, ok := resourcev2.SessionFromContext(hook)
			require.True(t, ok)
			require.Equal(t, sourceConnection, session.Connection.ID)
			_, err = SourceFor(hook, "registry")
			require.ErrorIs(t, err, ErrNoSourceContext)
		})
	}
}

func TestSourceForWithoutHostFailsClosedInEitherRegistrationOrder(t *testing.T) {
	_, lookupErr := SourceFor(t.Context(), "registry")
	require.ErrorIs(t, lookupErr, ErrNoSourceContext)
	for _, first := range []string{"credential", "resource"} {
		t.Run(first, func(t *testing.T) {
			m, err := NewManager(fixtureOwner, PluginOpts{Slots: []Slot{{Name: "registry", Accepts: []string{TypeBearer}}}})
			require.NoError(t, err)
			var missing, undeclared error
			c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
				_, undeclared = SourceFor(ctx, canary)
				_, missing = SourceFor(ctx, "registry")
				return nil, fmt.Errorf("%s: %w", canary, missing)
			}, nil)
			p := &sdk.Plugin{}
			if first == "credential" {
				p.RegisterCapability(PluginID, &Plugin{Impl: m})
				sdk.RegisterResourcePlugin(p, c)
			} else {
				sdk.RegisterResourcePlugin(p, c)
				p.RegisterCapability(PluginID, &Plugin{Impl: m})
			}
			_, err = c.StartConnection(t.Context(), sourceConnection)
			require.ErrorIs(t, undeclared, ErrUnknownSlot)
			require.NotContains(t, undeclared.Error(), canary)
			var f *FailureError
			require.ErrorAs(t, missing, &f)
			require.Equal(t, "registry", f.Slot)
			require.ErrorIs(t, missing, ErrCredentialRequired)
			requireNativeCredentialClass(t, err, "UNAUTHORIZED")
		})
	}
}

func requireNativeCredentialClass(t *testing.T, err error, code string) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, code, resourcev2.ErrorCode(err))
	var native *resourcev2.ResourceOperationError
	require.ErrorAs(t, err, &native)
	require.Equal(t, &resourcev2.ResourceOperationError{Code: code}, native)
	require.NotContains(t, err.Error(), canary)
	require.NotContains(t, err.Error(), ErrCredentialRequired.Error())
	require.NotContains(t, err.Error(), ErrInteractionRequired.Error())
	require.NotContains(t, err.Error(), ErrAccessRequired.Error())
}

// The native acquisition and independent callers share synctest's virtual
// clock. Check the actual cancellation links before, at, and after the hook's
// original deadline. The companion mTLS test checks the host's wire deadline.
func TestSourceWireLifetimesDuringAcquisition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var unary, normal, leaf, independent context.Context
		var endUnary, endNormal, endLeaf, endIndependent, cancelLeaf, cancelDeadline context.CancelFunc
		var hookDeadline time.Time
		c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
			source, err := SourceFor(ctx, "api")
			if err != nil {
				return nil, err
			}
			live, ok := source.(*liveSource)
			if !ok {
				return nil, fmt.Errorf("expected SDK live source, got %T", source)
			}
			g := live.generation
			hookDeadline, _ = ctx.Deadline()
			unary, endUnary = g.call(context.Background(), false)
			normal, endNormal = g.call(ctx, true)
			var child context.Context
			child, cancelLeaf = context.WithCancel(ctx)
			leaf, endLeaf = g.call(child, true)
			child, cancelDeadline = context.WithDeadline(context.WithoutCancel(ctx), hookDeadline)
			independent, endIndependent = g.call(child, true)
			return &nativeConsumer{}, nil
		}, nil)
		m, err := NewManager(fixtureOwner, PluginOpts{Slots: []Slot{{Name: "api", Accepts: []string{TypeBearer}}}})
		require.NoError(t, err)
		(&Plugin{Impl: m}).bindCredentialSources(c)
		refs, err := m.sources.bindings([]*pb.Source{{Slot: "api", SourceRef: []byte("scope")}})
		require.NoError(t, err)
		// No RPC in this test: exercise only registry publication and context construction.
		client := &hostClient{generation: testCallbackGeneration(t)}
		require.NoError(t, m.sources.attach(t.Context(), client, sourceConnection, 1, refs))
		start, end := context.WithTimeout(t.Context(), 5*time.Second)
		defer end()
		began := time.Now() // Virtual time inside this bubble.
		_, err = c.StartConnection(start, sourceConnection)
		require.NoError(t, err)
		defer endUnary()
		defer endNormal()
		defer endLeaf()
		defer endIndependent()
		defer cancelLeaf()
		defer cancelDeadline()
		d, has := unary.Deadline()
		require.True(t, has)
		require.Equal(t, began.Add(5*time.Second), d, "Get takes the earlier initiating RPC deadline")
		_, has = normal.Deadline()
		require.False(t, has, "the hook shed its local acquisition deadline")
		_, has = leaf.Deadline()
		require.False(t, has, "WithCancel(hook) follows the completed acquisition")
		d, has = independent.Deadline()
		require.True(t, has)
		require.Equal(t, hookDeadline, d, "WithoutCancel plus WithDeadline reinstated a local timer")
		<-time.After(time.Until(hookDeadline) - time.Nanosecond)
		synctest.Wait()
		require.ErrorIs(t, unary.Err(), context.DeadlineExceeded)
		require.NoError(t, independent.Err(), "independent Watch remains live just before its deadline")
		<-time.After(time.Nanosecond)
		synctest.Wait()
		require.ErrorIs(t, independent.Err(), context.DeadlineExceeded)
		require.NoError(t, normal.Err(), "a successful acquisition never cancels its hook at the old deadline")
		require.NoError(t, leaf.Err(), "a cancelable child of the hook also survives")
		cancelLeaf()
		synctest.Wait()
		require.ErrorIs(t, leaf.Err(), context.Canceled)
		require.NoError(t, normal.Err(), "canceling a child does not cancel the ordinary Watch")
		_, err = c.StopConnection(t.Context(), sourceConnection)
		require.NoError(t, err)
		synctest.Wait()
		require.ErrorIs(t, normal.Err(), context.Canceled)
	})
}
