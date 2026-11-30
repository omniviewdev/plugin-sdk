package credential

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type bindExportGate struct {
	entered chan sdktrace.ReadOnlySpan
	release chan struct{}
	wait    workerWait
}

func (g bindExportGate) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	for _, span := range spans {
		if span.InstrumentationScope().Name == credentialScope && span.SpanKind() == trace.SpanKindServer &&
			span.Name() == strings.TrimPrefix(pb.CredentialBinding_Bind_FullMethodName, "/") {
			g.entered <- span
			return g.wait(g.release, "release server Bind exporter")
		}
	}
	return nil
}

func (bindExportGate) Shutdown(context.Context) error { return nil }

// Keep ServeCredentials' real broker offer and proof, but capture the generated
// client's reply directly from the primary connection, without credentialConn.
type rawBindCapture struct {
	pb.CredentialBindingClient
	auth    channelCheck
	reply   *pb.Version
	err     error
	trailer metadata.MD
}

func (c *rawBindCapture) Bind(ctx context.Context, req *pb.BindRequest, opts ...grpc.CallOption) (*pb.Version, error) {
	opts = append(opts, grpc.PerRPCCredentials(c.auth), grpc.Trailer(&c.trailer))
	c.reply, c.err = c.CredentialBindingClient.Bind(ctx, req, opts...)
	return c.reply, c.err
}

func TestRawBindReplyRequiresLiveGenerationAfterExport(t *testing.T) {
	for _, mode := range []string{"healthy", "retired"} {
		t.Run(mode, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			f := newBrokerFixture(t, clock, testOpts(clock))
			handshake(t, f.client)
			raw := &rawBindCapture{
				CredentialBindingClient: pb.NewCredentialBindingClient(f.conn), auth: f.client.capturePrimary,
			}
			f.client.bindRPC = raw

			gate := bindExportGate{make(chan sdktrace.ReadOnlySpan, 1), make(chan struct{}), workerSignals(t)}
			prev := otel.GetTracerProvider()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(gate))
			otel.SetTracerProvider(tp)
			t.Cleanup(func() {
				otel.SetTracerProvider(prev)
				require.NoError(t, tp.Shutdown(context.Background()))
			})
			release := sync.OnceFunc(func() { close(gate.release) })
			defer release()
			type result struct {
				stop func()
				err  error
			}
			done := make(chan result, 1)
			go func() {
				stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
				done <- result{stop, err}
			}()

			span := awaitValue(t, gate.entered, "successful native Bind reached server exporter")
			require.Contains(t, span.Attributes(), attribute.Int(codeAttribute, int(codes.OK)))
			published := f.manager.callbackClient()
			require.NotNil(t, published, "plugin must already have published the proven callback")
			f.client.mu.RLock()
			socket := f.client.binding.callback
			f.client.mu.RUnlock()
			require.NotNil(t, socket)
			require.NoError(t, socket.Err())
			require.Nil(t, f.client.currentBind(), "host must still be waiting for the wire reply")
			if mode == "retired" {
				require.NoError(t, (&Plugin{Impl: f.manager}).Close())
				awaitSignal(t, published.generation.lifetime.Done(), "published plugin generation retired")
				awaitSignal(t, socket.Done(), "host observed the proven callback socket close")
			}
			release()
			got := awaitValue(t, done, "host completed Bind receipt")
			if got.stop != nil {
				t.Cleanup(got.stop)
			}
			if mode == "healthy" {
				require.NoError(t, raw.err)
				require.Equal(t, protocol.Version, raw.reply.GetVersion())
				require.NoError(t, got.err)
				require.NotNil(t, f.client.currentBind())
				return
			}
			require.Nil(t, raw.reply)
			wantFailure{code: codes.Unauthenticated}.wire(t, raw.err, raw.trailer)
			require.Nil(t, got.stop)
			wantFailure{code: codes.Unauthenticated}.host(t, got.err)
			require.Nil(t, f.client.currentBind())
			require.Nil(t, f.manager.callbackClient())
		})
	}
}
