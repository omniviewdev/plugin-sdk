package credential //nolint:testpackage // Independent raw consumer does not cooperate by cancelling its own watch.

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestReplacedOrUncertainAttachmentClosesQuietHostWatch(t *testing.T) {
	for _, applied := range []bool{true, false} {
		name := "lost-reply"
		if applied {
			name = "accepted"
		}
		t.Run(name, func(t *testing.T) {
			var scope callbackScopes
			source, slots := callbackTestSource(t, &scope)
			entered, exited, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var closes atomic.Int32
			host := &callbackTestHost{watch: func(ctx context.Context, _ []byte) (Replacement, ReplacementStream, error) {
				return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{recv: func() (Replacement, error) {
					close(entered)
					// No updates ever. Either cancellation or a concurrent Close must unblock Recv.
					select {
					case <-ctx.Done():
					case <-closed:
					}
					close(exited)
					return Replacement{}, context.Canceled
				}, close: func() error {
					if closes.Add(1) == 1 {
						close(closed)
					}
					return nil
				}}, nil
			}}
			client := callbackTestRPC(t, host, &scope)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w, err := client.Watch(ctx, source)
			require.NoError(t, err)
			first, err := recvBoundWatch(t, w, "quiet watch snapshot")
			require.NoError(t, err)
			require.Equal(t, uint64(1), first.GetRevision())
			awaitSignal(t, entered, "quiet upstream reader")
			finish, err := scope.stageSources("profile", 2, []SourceRef{{Slot: "api", Ref: []byte("successor")}}, slots)
			require.NoError(t, err)
			finish(applied)
			awaitSignal(t, closed, "revoked subscription close without peer Recv")
			awaitSignal(t, exited, "revoked upstream reader exit")
			require.Equal(t, int32(1), closes.Load())
			last, err := recvBoundWatch(t, w, "quiet watch retirement")
			require.Nil(t, last)
			require.Equal(t, codes.PermissionDenied, status.Code(err))
		})
	}
}

type failedAttachment struct{ pb.CredentialPluginClient }

func (p failedAttachment) AttachSources(
	ctx context.Context, r *pb.SourceSet, opts ...grpc.CallOption,
) (*pb.Version, error) {
	// The real plugin refuses this valid wire request without learning the
	// successor. Its still-live generation cannot clean up on the host's behalf.
	stale := &pb.SourceSet{Version: r.GetVersion(), ConnectionId: r.GetConnectionId(),
		BindingRevision: 1, Slots: r.GetSlots()}
	return p.CredentialPluginClient.AttachSources(ctx, stale, opts...)
}

func TestFailedAttachEndsPublicQuietSubscription(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("initial")))
	native, sub := f.start(t, "initial")
	f.client.rpc = failedAttachment{f.client.rpc}
	err := f.client.AttachSources(ctx, sourceConnection, 2, fixtureSourceRefs("next"))
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	awaitSignal(t, sub.done, "host revocation without a new watch notification")
	_, err = native.source.Get(ctx)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "the plugin still has the old ref")
	_, err = nextSourceReplacement(t, native.watch)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.NoError(t, native.watch.Close())
}

func TestHostWillNotSendSourceRefAsLeaseHandle(t *testing.T) {
	var scope callbackScopes
	source, _ := callbackTestSource(t, &scope)
	lease := callbackTestLease()
	original := bytes.Clone(lease.Material["token"])
	host := &callbackTestHost{get: func(_ context.Context, ref []byte) (Lease, error) {
		lease.Handle = ref
		return lease, nil
	}}
	reply, err := callbackTestRPC(t, host, &scope).Get(t.Context(), source)
	require.Nil(t, reply)
	require.Equal(t, codes.Internal, status.Code(err))
	require.Empty(t, status.Convert(err).Message())
	require.Equal(t, original, lease.Material["token"], "rejecting a borrowed result must not wipe the host's cache")
}

func TestRawHostReplyCannotOutliveItsInstallationDuringTelemetry(t *testing.T) {
	for _, method := range []string{pb.CredentialHost_Get_FullMethodName, pb.CredentialHost_Watch_FullMethodName} {
		t.Run(method, func(t *testing.T) {
			var scope callbackScopes
			source, slots := callbackTestSource(t, &scope)
			staged := make(chan error, 1)
			onCredentialSpanEnd(t, trace.SpanKindServer, method, func() {
				finish, err := scope.stageSources("profile", 2, nil, slots)
				if err == nil {
					finish(true)
				}
				staged <- err
			})
			host := &callbackTestHost{
				get: func(context.Context, []byte) (Lease, error) { return callbackTestLease(), nil },
				watch: func(context.Context, []byte) (Replacement, ReplacementStream, error) {
					return Replacement{Revision: 1, Status: StatusActive}, callbackTestUpdates{
						recv:  func() (Replacement, error) { return Replacement{}, ErrAccessRequired },
						close: func() error { return nil },
					}, nil
				},
			}
			raw := callbackTestRPC(t, host, &scope)
			var trailer metadata.MD
			var err error
			if method == pb.CredentialHost_Get_FullMethodName {
				var reply *pb.LeaseReply
				reply, err = raw.Get(t.Context(), source, grpc.Trailer(&trailer))
				require.Nil(t, reply)
			} else {
				w, openErr := raw.Watch(t.Context(), source)
				require.NoError(t, openErr)
				first, firstErr := recvBoundWatch(t, w, "current raw snapshot")
				require.NoError(t, firstErr)
				require.Equal(t, uint64(1), first.GetRevision())
				var last *pb.Replacement
				last, err = recvBoundWatch(t, w, "retired raw terminal")
				require.Nil(t, last)
				trailer = w.Trailer()
			}
			require.NoError(t, awaitValue(t, staged, "scope replaced after native completion"))
			wantFailure{code: codes.PermissionDenied}.wire(t, err, trailer)
		})
	}
}
