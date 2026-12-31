package credential //nolint:testpackage // Check the actual SDK registration and native error identity.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

func TestCredentialRegistrationReplacementUninstallsOldHook(t *testing.T) {
	for _, replace := range []string{"credential", "resource", "both"} {
		t.Run(replace, func(t *testing.T) {
			p := &sdk.Plugin{}
			newController := func() (*resourcev2.Controller[nativeConsumer], *context.Context) {
				var hook context.Context
				c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
					hook = ctx
					return &nativeConsumer{}, nil
				}, nil)
				return c, &hook
			}
			old, oldHook := newController()
			sdk.RegisterResourcePlugin(p, old)
			consumer := hostClientManager(t, TypeBearer)
			p.RegisterCapability(PluginID, &Plugin{Impl: consumer})
			require.NotNil(t, consumer.sources)

			current, currentHook := old, oldHook
			if replace != "credential" {
				current, currentHook = newController()
				sdk.RegisterResourcePlugin(p, current)
			}
			if replace != "resource" {
				opts := testOpts(timeutil.NewFakeClock()) // An issuer with no consumer slots.
				opts.Slots = nil
				issuer, err := NewManager(fixtureOwner, opts)
				require.NoError(t, err)
				p.RegisterCapability(PluginID, &Plugin{Impl: issuer})
				require.Nil(t, issuer.sources)
				require.Nil(t, consumer.sources)
			}
			_, err := old.StartConnection(t.Context(), sourceConnection)
			require.NoError(t, err)
			require.Equal(t, "*resourcev2.acquisitionContext", fmt.Sprintf("%T", *oldHook))
			_, err = SourceFor(*oldHook, "api")
			require.ErrorIs(t, err, ErrNoSourceContext)
			if current != old {
				_, err = current.StartConnection(t.Context(), sourceConnection)
				require.NoError(t, err)
				_, err = SourceFor(*currentHook, "api")
				if replace == "resource" {
					require.ErrorIs(t, err, ErrCredentialRequired, "the surviving consumer moved to the new registry")
				} else {
					require.ErrorIs(t, err, ErrNoSourceContext)
				}
			}
		})
	}
}

func TestCredentialStartProjectionPreservesOrdinaryErrorIdentity(t *testing.T) {
	store := &sourceStore{}
	native := &resourcev2.ResourceOperationError{Code: "CONNECTION_ERROR", Message: "ordinary public message"}
	for _, err := range []error{errors.New("native"), native, fmt.Errorf("native wrapper: %w", native),
		status.Error(codes.Canceled, "native"), errors.Join(native, context.DeadlineExceeded)} {
		require.Same(t, err, store.CredentialStartError(err))
	}

	// A provider that found another system and could not get a credential says the first: the person is asked.
	moved := errors.Join(resourcev2.NewReplaced("sha256:two"), SourceError(1))
	require.Same(t, moved, store.CredentialStartError(moved))

	// The controller joins cleanup errors on its normal path. The opted-in
	// start must preserve the original native error in that tree, not replace it.
	var lookup error
	c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
		_, lookup = SourceFor(ctx, "api")
		return nil, native
	}, nil)
	(&Plugin{Impl: hostClientManager(t, TypeBearer)}).bindCredentialSources(c)
	_, err := c.StartConnection(t.Context(), sourceConnection)
	require.ErrorIs(t, lookup, ErrCredentialRequired)
	var restored *resourcev2.ResourceOperationError
	require.ErrorAs(t, err, &restored)
	require.Same(t, native, restored)
}

func TestCredentialStartProjectionOnResourceChannel(t *testing.T) {
	access := &FailureError{Kind: ErrAccessRequired, Slot: "api"}
	for _, tc := range []struct {
		name string
		join func(error) error
		code string
		grpc codes.Code
	}{
		{"missing", func(missing error) error { return missing }, "UNAUTHORIZED", codes.Unauthenticated},
		{"go-cancel", func(missing error) error {
			return errors.Join(missing, context.Canceled)
		}, "CANCELLED", codes.Canceled},
		{"go-deadline", func(missing error) error {
			return errors.Join(missing, context.DeadlineExceeded)
		}, "TIMEOUT", codes.DeadlineExceeded},
		{"grpc-cancel", func(missing error) error {
			return errors.Join(missing, errors.Join(access, status.Error(codes.Canceled, canary)))
		}, "CANCELLED", codes.Canceled},
		{"grpc-deadline", func(missing error) error {
			return errors.Join(access, errors.Join(missing, status.Error(codes.DeadlineExceeded, canary)))
		}, "TIMEOUT", codes.DeadlineExceeded},
		{"permission-first", func(missing error) error {
			return errors.Join(access, missing)
		}, "FORBIDDEN", codes.PermissionDenied},
		{"authentication-first", func(missing error) error {
			return errors.Join(missing, access)
		}, "UNAUTHORIZED", codes.Unauthenticated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			classified := make(chan codes.Code, 1)
			c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
				_, missing := SourceFor(ctx, "api")
				if !errors.Is(missing, ErrCredentialRequired) {
					return nil, errors.New("expected missing declared slot during native construction")
				}
				err := fmt.Errorf("%s: %w", canary, tc.join(missing))
				classified <- status.Code(serverError(err, nil))
				return nil, err
			}, nil)
			p := &sdk.Plugin{}
			sdk.RegisterResourcePlugin(p, c)
			p.RegisterCapability(PluginID, &Plugin{Impl: hostClientManager(t, TypeBearer)})
			transport := testTLS(t, timeutil.NewFakeClock())
			s := grpc.NewServer(grpc.Creds(transport))
			rp.RegisterServer(s, c)
			remote := rp.NewClient(connectFixture(t, s, transport, nil))
			_, err := remote.StartConnection(t.Context(), sourceConnection)
			var typed *resourcev2.ResourceOperationError
			require.ErrorAs(t, err, &typed)
			credentialClass := awaitValue(t, classified, "reference credential classification")
			require.Equal(t, tc.grpc, credentialClass, "reference credential classification")
			require.Equal(t, credentialClass, status.Code(typed.Err))
			require.Equal(t, tc.code, typed.Code)
			require.Empty(t, typed.Message)
			require.Len(t, status.Convert(typed.Err).Details(), 1, "resource classification, not a localized sentence")
			require.NotContains(t, status.Convert(typed.Err).Proto().String(), canary)
		})
	}
}

func TestCanceledProfileChangeKeepsAttachmentForNextStart(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("original")))
	old, _ := f.start(t, "original")

	// A borrowed client keeps teardown in progress after stageInventory
	// has marked the route changing, but before it can commit its inventory.
	borrowed := make(chan context.Context, 1)
	release := make(chan struct{})
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	borrowResult := make(chan error, 1)
	go func(gate <-chan struct{}) {
		borrowResult <- f.controller.WithClient(ctx, resourcev2.AccessRoute{Connection: sourceConnection},
			func(native context.Context, _ *nativeConsumer) error {
				borrowed <- native
				<-gate
				return native.Err()
			})
	}(release)
	native := awaitValue(t, borrowed, "borrowed native client")
	edit, cancel := context.WithCancel(ctx)
	defer cancel()
	changed := []types.Connection{{ID: sourceConnection, Data: map[string]any{"mode": "different"}}}
	updated := make(chan error, 1)
	go func() { updated <- f.controller.ApplyConnections(edit, changed) }()
	awaitSignal(t, native.Done(), "staged profile teardown")
	cancel()
	close(release)
	release = nil
	require.ErrorIs(t, awaitValue(t, borrowResult, "borrowed client release"), context.Canceled)
	require.ErrorIs(t, awaitValue(t, updated, "canceled inventory result"), context.Canceled)
	requireRetiredSource(t, old)
	fresh, _ := f.start(t, "original")
	l, err := fresh.source.Get(ctx)
	require.NoError(t, err)
	l.Wipe()
	require.NoError(t, f.controller.ApplyConnections(ctx, changed))
	requireRetiredSource(t, fresh)
	_, err = f.controller.StartConnection(ctx, sourceConnection)
	requireNativeCredentialClass(t, err, "UNAUTHORIZED")
}

// decoratedCredential is the usual go-plugin way to decorate a capability.
type decoratedCredential struct{ *Plugin }

func TestCredentialRegistrationBindsAWrapperEmbeddingThePlugin(t *testing.T) {
	for _, resourceFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("resourceFirst=%v", resourceFirst), func(t *testing.T) {
			p := &sdk.Plugin{}
			var hook context.Context
			c := sourceController(t, func(ctx context.Context) (*nativeConsumer, error) {
				hook = ctx
				return &nativeConsumer{}, nil
			}, nil)
			consumer := hostClientManager(t, TypeBearer)
			register := func() { p.RegisterCapability(PluginID, &decoratedCredential{&Plugin{Impl: consumer}}) }
			if resourceFirst {
				sdk.RegisterResourcePlugin(p, c)
				register()
			} else {
				register()
				sdk.RegisterResourcePlugin(p, c)
			}
			require.NotNil(t, consumer.sources, "the wrapped plugin was not bound to the controller")

			_, err := c.StartConnection(t.Context(), sourceConnection)
			require.NoError(t, err)
			_, err = SourceFor(hook, "api")
			require.ErrorIs(t, err, ErrCredentialRequired, "the declared slot is unattached, not absent")

			// Replacing the wrapped capability detaches it exactly as for a bare plugin.
			opts := testOpts(timeutil.NewFakeClock())
			opts.Slots = nil
			issuer, err := NewManager(fixtureOwner, opts)
			require.NoError(t, err)
			p.RegisterCapability(PluginID, &Plugin{Impl: issuer})
			require.Nil(t, consumer.sources)
		})
	}
}
