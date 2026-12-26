package plugin

import (
	"context"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// rawStreamErrorMessage opens a failing action stream with the given feature
// announcement (none when empty) and returns the error_message the server sent.
func rawStreamErrorMessage(t *testing.T, announced string) string {
	t.Helper()
	failure := resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable.")
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
			if err := emit(ctx, out, readyEvent()); err != nil {
				return err
			}
			return failure
		},
	})
	request := scriptedRequest("stream", "")
	p, err := resourcev2.ToProtoActionRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx := acceptedCatalogContext(t.Context(), t, c, request.Route)
	if announced != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, announced)
	}
	ctx, err = outgoingSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Open the stream without the client's announcement.
	stream, err := c.conn.NewStream(
		ctx, &resourcepb.ResourceAncillary_ServiceDesc.Streams[1],
		resourcepb.ResourceAncillary_StreamAction_FullMethodName,
		grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SendMsg(&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: p}); err != nil {
		t.Fatal(err)
	}
	if err = stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	var last *resourcepb.ActionStreamEvent
	for {
		event := &resourcepb.ActionStreamEvent{}
		e := &envelope{message: event}
		if err = stream.RecvMsg(e); err != nil {
			break
		}
		last = event
	}
	if last == nil || last.GetType() != "unknown" || last.GetErrorCode() != "UNAVAILABLE" {
		t.Fatalf("the stream ended with %v, want the UNAVAILABLE event of an unknown outcome", last)
	}
	return last.ErrorMessage
}

// A host that did not announce actionCancellation refuses a field it does not know, so
// error_message crosses only to a host that did.
func TestErrorMessageCrossesOnlyToAHostThatAnnouncedActionCancellation(t *testing.T) {
	if got := rawStreamErrorMessage(t, string(resourcev2.FeatureActionCancellation)); got != "The cluster is unreachable." {
		t.Fatalf("a host that announced it read %q", got)
	}
	for _, announced := range []string{"", "derivedFacts,historyDeclarations"} {
		if got := rawStreamErrorMessage(t, announced); got != "" {
			t.Fatalf("a host that announced %q was sent the sentence %q", announced, got)
		}
	}
}

// The client announces the trait on action streams too, so a plugin may send the sentence.
func TestStreamActionAnnouncesActionCancellation(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
			if err := emit(ctx, out, readyEvent()); err != nil {
				return err
			}
			return resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable.")
		},
	})
	events, err := runStream(t, c, scriptedRequest("stream", ""))
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.Error == nil || last.Error.Message != "The cluster is unreachable." {
		t.Fatalf("the host read %#v", last.Error)
	}
}

// A client refuses, before any call, an operation ID or a CancelAction that a plugin
// not stating actionCancellation would fail unclearly.
func TestClientRefusesCancellationOfAPluginThatDoesNotStateIt(t *testing.T) {
	var ran atomic.Int32
	// Keep prepared dispatch available while withholding actionCancellation.
	strip := func(ctx context.Context) context.Context {
		md, _ := metadata.FromIncomingContext(ctx)
		md = md.Copy()
		md.Set(featureExtensionsMetadata, string(resourcev2.FeaturePreparedActions))
		return metadata.NewIncomingContext(ctx, md)
	}
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming(), scriptedFinite()},
		finite: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
			ran.Add(1)
			return resourcev2.Value{Kind: "string", String: "done"}, nil
		},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
			ran.Add(1)
			return emitAll(ctx, out, readyEvent(), completeEvent("done"))
		},
	},
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			return h(strip(ctx), req)
		}),
	)
	features, err := c.Features(t.Context())
	if err != nil || features.Has(resourcev2.FeatureActionCancellation) || !features.Has(resourcev2.FeaturePreparedActions) {
		t.Fatalf("the plugin stated %v, %v: want prepared actions without cancellation", features.Traits, err)
	}
	route := actionInput().Route
	catalog, err := c.Catalog(t.Context(), resourcev2.CatalogRequest{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	ctx := resourcev2.WithCatalogRevision(t.Context(), catalog.Revision)

	if _, err := c.Action(ctx, scriptedRequest("finite", "op-1")); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("a finite action with an operation ID: %v, want UNSUPPORTED", err)
	}
	if err := c.StreamAction(ctx, scriptedRequest("stream", "op-2"), make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 4)); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("a streaming action with an operation ID: %v, want UNSUPPORTED", err)
	}
	if found, err := c.CancelAction(ctx, "op-3"); found || resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("CancelAction found=%v, err=%v, want UNSUPPORTED", found, err)
	}
	actions, err := c.GetActions(ctx, route, catalog.Types[0].Type)
	if err != nil || len(actions) != 2 {
		t.Fatalf("discover cancellation test actions: %v, %v", actions, err)
	}
	for _, descriptor := range actions {
		request := scriptedRequest(descriptor.ID, "op-4")
		request.ExpectedDescriptor = &descriptor
		result := runPreparedAction(ctx, c, request, catalog.Types[0], descriptor.Streaming)
		if resourcev2.ErrorCode(result.err) != "UNSUPPORTED" {
			t.Fatalf("prepared action %s with an operation ID: %v, want UNSUPPORTED", descriptor.ID, result.err)
		}
	}
	if got := ran.Load(); got != 0 {
		t.Fatalf("%d actions reached the plugin", got)
	}
	// An action without an operation ID is as before.
	if _, err := c.Action(ctx, scriptedRequest("finite", "")); err != nil {
		t.Fatalf("a finite action without an operation ID: %v", err)
	}
}
