package signalsplugin_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// What follows runs on a real gRPC connection, with the SDK's server and dial options: the interceptors, the stats
// handlers, the limits of a message and the codec that the SDK registers.

func TestAStreamStatusTextReachesNoSpan(t *testing.T) {
	exporter := installTracing(t)
	info := &errdetails.ErrorInfo{Reason: canary, Domain: canary}
	detailed, err := status.New(codes.Unavailable, canary).WithDetails(info)
	require.NoError(t, err)
	conn := serveRogue(t, &rogue{open: func(signalspb.SignalsPlugin_OpenServer) error { return detailed.Err() }})
	client := signalsplugin.NewClient(conn)
	defer client.Close(t.Context())

	ctx, parent := otel.Tracer("test").Start(t.Context(), "parent")
	rec := newRecorder()
	_, err = client.Open(ctx, logsRequest("prod"), rec)
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.NotContains(t, err.Error(), canary)
	parent.End()

	spans := exporter.GetSpans()
	require.NotEmpty(t, spans)
	for _, span := range spans {
		require.NotContains(t, everythingAbout(span.Snapshot()), canary, "span %q holds text of a plugin", span.Name)
		require.NotContains(t, span.Name, "SignalsPlugin")
	}
}

// One stream carries the sessions of every caller, so the stream is made from the client's own context and never from
// the context of the caller who happened to open the first session: no plugin context, no outgoing metadata, no
// baggage and no trace state of a caller reaches the plugin.
func TestTheStreamCarriesNothingOfTheContextOfWhoOpenedIt(t *testing.T) {
	installTracing(t)
	seen := make(chan metadata.MD, 1)
	plugin := make(chan *types.PluginContext, 1)
	provider := &streamProvider{fake: neverCalled(t), open: func(
		ctx context.Context, _ signals.OpenRequest, _ signals.Sink,
	) (signals.Session, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		seen <- md
		plugin <- types.PluginContextFromContext(ctx)
		return newLiveSession(), nil
	}}
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) })
	client := signalsplugin.NewClient(conn)
	defer client.Close(t.Context())

	member, err := baggage.NewMember("user", canary)
	require.NoError(t, err)
	bag, err := baggage.New(member)
	require.NoError(t, err)
	state, err := trace.ParseTraceState("vendor=" + strings.ToLower(canary))
	require.NoError(t, err)
	ctx, parent := otel.Tracer("test").Start(t.Context(), "parent")
	defer parent.End()
	ctx = trace.ContextWithSpanContext(ctx, parent.SpanContext().WithTraceState(state))
	ctx = baggage.ContextWithBaggage(ctx, bag)
	ctx = types.WithPluginContext(ctx, &types.PluginContext{
		RequestID: "request-" + canary, RequesterID: "requester-" + canary,
		Connection: &types.Connection{ID: "connection-" + canary, Data: map[string]any{"token": canary}},
	})
	ctx = metadata.AppendToOutgoingContext(ctx, "x-leak", canary, "omniview-requester-id", canary)

	_, err = client.Open(ctx, logsRequest("prod"), newRecorder())
	require.NoError(t, err)
	md := <-seen
	for key, values := range md {
		require.NotContains(t, key, "omniview-")
		require.NotContains(t, key, "x-leak")
		for _, value := range values {
			require.NotContains(t, strings.ToLower(value), strings.ToLower(canary), "%s holds text of the caller", key)
		}
	}
	require.Empty(t, md.Get("baggage"))
	require.Empty(t, md.Get("tracestate"))
	require.Nil(t, <-plugin)
}

// gRPC refuses a message of the host that is over the cap of the signals wire from the length that it announces, as
// it does for Describe and Query.
//
// It is skipped under the race detector, for the reason that the test of the unary calls gives: gRPC's transport races
// with itself when it refuses a message from its announced length.
func TestAStreamMessageOverTheWireCapIsRefusedByGRPCBeforeItIsRead(t *testing.T) {
	if raceDetector {
		t.Skip("gRPC's transport races with itself when it refuses a message from its announced length")
	}
	provider := &streamProvider{fake: neverCalled(t)}
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) })
	for _, size := range []int{signals.MaxWireMessageBytes + 1, 20 << 20} {
		fill := size - 2 - 4
		message := protowire.AppendVarint(protowire.AppendTag(nil, 99, protowire.BytesType), uint64(fill))
		message = append(message, make([]byte, fill)...)
		stream, err := signalspb.NewSignalsPluginClient(conn).Open(t.Context(), grpc.ForceCodecV2(rawCodec{data: message}),
			grpc.MaxCallSendMsgSize(64<<20))
		require.NoError(t, err)
		require.NoError(t, stream.SendMsg(struct{}{}))
		_, err = stream.Recv()
		require.Equal(t, codes.ResourceExhausted, status.Code(err), "%d bytes: %v", size, err)
	}
}

// What a plugin sends is read as the host reads it: a message over the cap of the wire is refused by the client's own
// limit, and the session that was open ends with a sentence of the SDK.
func TestAStreamMessageOfAPluginOverTheCapEndsItsSessions(t *testing.T) {
	if raceDetector {
		t.Skip("gRPC's transport races with itself when it refuses a message from its announced length")
	}
	opened := make(chan struct{})
	conn := serveRogue(t, &rogue{open: func(stream signalspb.SignalsPlugin_OpenServer) error {
		in, err := stream.Recv()
		if err != nil {
			return err
		}
		isOpen := &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}
		if err = stream.Send(&signalspb.OpenOutput{Session: in.GetSession(), Output: isOpen}); err != nil {
			return err
		}
		close(opened)
		// A frame whose text is over the cap of a message.
		over := &signalspb.OpenOutput_Event{Event: &signalspb.SessionEvent{
			Message: strings.Repeat("m", signals.MaxWireMessageBytes+1),
		}}
		return stream.Send(&signalspb.OpenOutput{Session: in.GetSession(), Output: over})
	}})
	client := signalsplugin.NewClient(conn)
	defer client.Close(t.Context())
	rec := newRecorder()
	_, err := client.Open(t.Context(), logsRequest("prod"), rec)
	<-opened
	if err != nil {
		// gRPC can report the refusal of the message before the host has read that the session is open: the session
		// never opened, and the caller has the code that gRPC gave, with the sentence of that code.
		require.Equal(t, codes.ResourceExhausted, status.Code(err))
		require.Equal(t, signals.FailTooLarge.Sentence(), status.Convert(err).Message())
		return
	}
	end := rec.ended(t)
	require.Equal(t, signals.EndConnectionLost, end.Cause)
	require.NotContains(t, end.Message, "mmmm")
}
