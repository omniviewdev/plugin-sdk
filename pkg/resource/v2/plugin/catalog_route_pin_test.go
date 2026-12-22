package plugin

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

type relationshipCountingProvider struct {
	ancillaryFixtureProvider

	calls atomic.Int32
}

func (p *relationshipCountingProvider) GetRelationships(
	ctx context.Context,
	route resourcev2.AccessRoute,
	typ string,
) ([]resourcev2.RelationshipDescriptor, error) {
	p.calls.Add(1)
	return p.ancillaryFixtureProvider.GetRelationships(ctx, route, typ)
}

func TestQualifiedCatalogMetadataRejectsMalformedBeforeDispatch(t *testing.T) {
	route := testGet().Route
	ctx := resourcev2.WithCatalogRevisionForRoute(context.Background(), "test", route, "accepted")
	frame, err := marshalCatalogRevisionRoutes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, values := range [][]string{{string(frame), string(frame)}, {string(append(append([]byte(nil), frame...), 0))}, {""}, {string([]byte{1, 0, 1, 255})}} {
		p := &relationshipCountingProvider{}
		s := grpc.NewServer()
		RegisterServer(s, p)
		conn := pipe(t, s)
		outgoing := metadata.NewOutgoingContext(
			context.Background(),
			metadata.MD{catalogRevisionMetadata: {"cat-1"}, catalogRouteRevisionsMetadata: values},
		)
		var response resourcepb.AncillaryResponse
		err = conn.Invoke(
			outgoing,
			resourcepb.ResourceAncillary_Call_FullMethodName,
			&resourcepb.AncillaryRequest{
				Version:   contract.ResourceWire,
				Operation: "relationships",
				Route:     &resourcepb.AccessRoute{Connection: route.Connection},
				Type:      "opaque/type",
			},
			&response,
		)
		if resourcev2.ErrorCode(domainError(err)) != "RESET_REQUIRED" || p.calls.Load() != 0 {
			t.Fatalf("malformed route metadata dispatched: calls=%d err=%v", p.calls.Load(), err)
		}
	}
}

func TestRemovedResolveRelationshipsOperationIsUnknown(t *testing.T) {
	p := &relationshipCountingProvider{}
	s := grpc.NewServer()
	RegisterServer(s, p)
	conn := pipe(t, s)
	// An old client sent the operation name with the removed field 11 (a
	// RelationshipResolutionInput: an empty source GetInput and no targets).
	request := &resourcepb.AncillaryRequest{Version: contract.ResourceWire, Operation: "resolveRelationships"}
	field := protowire.AppendTag(nil, 11, protowire.BytesType)
	field = protowire.AppendBytes(field, protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), nil))
	request.ProtoReflect().SetUnknown(field)
	var response resourcepb.AncillaryResponse
	err := conn.Invoke(
		context.Background(),
		resourcepb.ResourceAncillary_Call_FullMethodName,
		request,
		&response,
	)
	if resourcev2.ErrorCode(domainError(err)) != "UNSUPPORTED" || p.calls.Load() != 0 {
		t.Fatalf("removed operation was not refused as unknown: calls=%d err=%v", p.calls.Load(), err)
	}
}

func TestQualifiedCatalogContextRejectsDuplicatesAndAggregateLimit(t *testing.T) {
	route := resourcev2.AccessRoute{Connection: "target"}
	ctx := resourcev2.WithCatalogRevisionForRoute(context.Background(), "test", route, "revision")
	ctx = resourcev2.WithCatalogRevisionForRoute(ctx, "test", route, "revision")
	if _, err := outgoingSession(ctx); resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("duplicate context: %v", err)
	}
	ctx = context.Background()
	for i := range 9 {
		//nolint:fatcontext // Accumulate all nine observations to exercise the aggregate limit.
		ctx = appendLargeRouteObservation(ctx, i)
	}
	if _, err := outgoingSession(ctx); resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("aggregate context: %v", err)
	}
}

func appendLargeRouteObservation(ctx context.Context, index int) context.Context {
	return resourcev2.WithCatalogRevisionForRoute(
		ctx,
		"test",
		resourcev2.AccessRoute{Connection: strconv.Itoa(index)},
		strings.Repeat("x", resourcev2.MaxCatalogRevisionBytes),
	)
}
