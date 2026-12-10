package plugin

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const testApplyDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testApplyRequest() resourcev2.ApplyRequest {
	get := testGet()
	get.Reference.Incarnation = new("native-uid/opaque")
	get.Reference.Address.Scope = []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "team-a"}}
	return resourcev2.ApplyRequest{
		Mode: resourcev2.ApplyPreview, Route: get.Route, Reference: get.Reference,
		ExpectedRevision: "rv:18446744073709551615", Representation: testRepresentation(),
		Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
			"spec": {Kind: "list", List: []resourcev2.Value{
				{Kind: "int64", Int: "-9223372036854775808"},
				{Kind: "uint64", Uint: "18446744073709551615"},
			}},
		}},
	}
}

func testApplyCatalog(includeApply bool) resourcev2.Catalog {
	scope := resourcev2.QueryScope{{Dimension: "namespace", Match: resourcev2.ScopeAny}}
	capabilities := []resourcev2.Capability{{Operation: resourcev2.OperationMutationUpdate, Scope: scope}}
	if includeApply {
		capabilities = append(capabilities, resourcev2.Capability{Operation: resourcev2.OperationApply, Scope: scope})
	}
	return resourcev2.Catalog{
		Provider: "test", Revision: "apply-observation", Coverage: resourcev2.Coverage{Kind: "complete"},
		Types: []resourcev2.ResourceType{{
			Type: "opaque/type", IdentityDimensions: []resourcev2.Dimension{{Name: "namespace"}},
			QueryDimensions: []resourcev2.Dimension{{Name: "namespace"}}, Representations: []resourcev2.Representation{testRepresentation()},
			Capabilities: capabilities,
			Facts:        []resourcev2.FactField{{Name: "kind", Kind: resourcev2.FactKindString}},
		}},
	}
}

func testApplyResult(in resourcev2.ApplyRequest) resourcev2.ApplyResult {
	result := resourcev2.ApplyResult{Record: resourcev2.Record{
		Reference: in.Reference, Body: in.Input, Representation: in.Representation,
		Coverage: resourcev2.Coverage{Kind: "complete"}, SourceRevision: new("predicted-or-written"),
	}}
	if in.Mode == resourcev2.ApplyPreview {
		result.IntentDigest = testApplyDigest
	}
	return result
}

func applyWireController(t *testing.T, apply func(context.Context, *struct{}, resourcev2.ApplyRequest) (resourcev2.ApplyResult, error)) *resourcev2.Controller[struct{}] {
	t.Helper()
	controller, err := resourcev2.NewController(resourcev2.Config[struct{}]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return testApplyCatalog(true), nil
		},
		Registrations: []resourcev2.Registration[struct{}]{
			{
				Type: "opaque/type", Connection: "explicit",
				Scope: resourcev2.QueryScope{{Dimension: "namespace", Match: resourcev2.ScopeOneOf, Values: new([]string{"team-a"})}},
				Apply: apply,
			},
			{
				Type: "opaque/type",
				Mutate: func(_ context.Context, _ *struct{}, request resourcev2.MutationRequest) (resourcev2.Record, error) {
					return testApplyResult(resourcev2.ApplyRequest{
						Reference: request.Reference, Representation: testRepresentation(), Input: request.Input,
					}).Record, nil
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := controller.Close(); err != nil {
			t.Error(err)
		}
	})
	return controller
}

func needApplyWireCode(t *testing.T, err error, want string) {
	t.Helper()
	if got := resourcev2.ErrorCode(err); got != want {
		t.Fatalf("error code = %q, want %q: %v", got, want, err)
	}
}

func protoApplyRequest(t *testing.T, in resourcev2.ApplyRequest) *resourcepb.Request {
	t.Helper()
	input, err := resourcev2.ToProtoApplyRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	return &resourcepb.Request{Version: resourcev2.WireVersion, Operation: &resourcepb.Request_Apply{Apply: input}}
}

func TestApplyWireNegotiatesAndPreservesBothPhases(t *testing.T) {
	seen := make(chan resourcev2.ApplyRequest, 2)
	controller := applyWireController(t, func(_ context.Context, _ *struct{}, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
		select {
		case seen <- in:
		default:
			return resourcev2.ApplyResult{}, resourcev2.NewError("INTERNAL", "Unexpected extra Apply dispatch.")
		}
		return testApplyResult(in), nil
	})
	server := grpc.NewServer()
	RegisterServer(server, controller)
	conn := pipe(t, server)
	client := NewClient(conn)
	in := testApplyRequest()
	ctx := acceptedCatalogContext(t.Context(), t, client, in.Route)

	// SDK v0.36 hosts know action cancellation but not Apply.
	if traits := rawFeatures(t, conn, sdkV036Announces); !slices.Contains(traits, resourcev2.FeatureActionCancellation) ||
		slices.Contains(traits, resourcev2.FeatureApply) {
		t.Fatalf("SDK v0.36 host got incompatible features: %v", traits)
	}
	legacy := resourcepb.NewResourceProviderClient(conn)
	legacyCtx := metadata.AppendToOutgoingContext(t.Context(), featureExtensionsMetadata, sdkV036Announces)
	legacyCatalog, err := legacy.Call(legacyCtx, &resourcepb.Request{
		Version: resourcev2.WireVersion, Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: &resourcepb.CatalogRequest{
			Route: &resourcepb.AccessRoute{Connection: in.Route.Connection},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if caps := legacyCatalog.GetCatalog().GetTypes()[0].Capabilities; len(caps) != 1 || caps[0].Operation != "mutationUpdate" {
		t.Fatalf("legacy catalog exposed an unknown operation or lost existing support: %v", caps)
	}
	_, err = legacy.Call(acceptedWireContext(legacyCtx, t, client, in.Route), protoApplyRequest(t, in))
	needApplyWireCode(t, domainError(err), "UNSUPPORTED")

	for _, mode := range []resourcev2.ApplyMode{resourcev2.ApplyPreview, resourcev2.ApplyCommit} {
		in.Mode = mode
		result, err := client.Apply(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case sent := <-seen:
			if !reflect.DeepEqual(sent, in) {
				t.Fatalf("provider received %+v, want %+v", sent, in)
			}
		default:
			t.Fatal("Apply did not reach the registration")
		}
		want := testApplyResult(in)
		if !reflect.DeepEqual(result.Record.Body, want.Record.Body) ||
			!reflect.DeepEqual(result.Record.Reference, want.Record.Reference) ||
			result.Record.Representation != want.Record.Representation ||
			*result.Record.SourceRevision != *want.Record.SourceRevision || result.IntentDigest != want.IntentDigest {
			t.Fatalf("result changed in transit: %+v", result)
		}
		in.IntentDigest = result.IntentDigest
	}
}

func TestApplyDerivedFactsRequireTheirOwnAnnouncement(t *testing.T) {
	derived := &resourcev2.DerivedFacts{Facts: map[string]resourcev2.FactValue{"kind": resourcev2.StringFact("Pod")}}
	controller := applyWireController(t, func(_ context.Context, _ *struct{}, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
		result := testApplyResult(in)
		result.Record.Derived = derived
		return result, nil
	})
	server := grpc.NewServer()
	RegisterServer(server, controller)
	conn := pipe(t, server)
	in := testApplyRequest()
	ctx := acceptedWireContext(t.Context(), t, NewClient(conn), in.Route)
	request := protoApplyRequest(t, in)
	for _, announceDerived := range []bool{false, true} {
		extensions := string(resourcev2.FeatureApply)
		if announceDerived {
			extensions += "," + string(resourcev2.FeatureDerivedFacts)
		}
		callCtx := metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, extensions)
		response, err := resourcepb.NewResourceProviderClient(conn).Call(callCtx, request)
		if err != nil {
			t.Fatal(err)
		}
		result, err := resourcev2.FromProtoApplyResult(response.GetApply())
		if err != nil {
			t.Fatal(err)
		}
		if (!announceDerived && result.Record.Derived != nil) ||
			(announceDerived && !reflect.DeepEqual(result.Record.Derived, derived)) {
			t.Fatalf("announced %q but got derived facts %+v", extensions, result.Record.Derived)
		}
	}
}

func TestApplyWireRejectsUnsafeModesAndPinsBeforeDispatch(t *testing.T) {
	var calls atomic.Int32
	controller := applyWireController(t, func(_ context.Context, _ *struct{}, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
		calls.Add(1)
		return testApplyResult(in), nil
	})
	server := grpc.NewServer()
	RegisterServer(server, controller)
	conn := pipe(t, server)
	client := NewClient(conn)
	in := testApplyRequest()
	ctx := announceFeatureExtensions(acceptedWireContext(t.Context(), t, client, in.Route))

	for _, tc := range []struct {
		name string
		code string
		edit func(*resourcepb.ApplyInput)
	}{
		{"missing mode", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.Mode = 0 }},
		{"unknown mode", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.Mode = 99 }},
		{"preview with digest", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.IntentDigest = new(testApplyDigest) }},
		{"preview with empty digest field", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.IntentDigest = new("") }},
		{"missing uid", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.Reference.Incarnation = nil }},
		{"missing revision", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.ExpectedRevision = "" }},
		{"missing representation revision", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.Representation.Revision = "" }},
		{"stale representation revision", "RESET_REQUIRED", func(p *resourcepb.ApplyInput) { p.Representation.Revision = "obsolete" }},
		{"wrong scope", "UNSUPPORTED", func(p *resourcepb.ApplyInput) { p.Reference.Address.Scope[0].Value = "team-b" }},
		{"commit without digest", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) { p.Mode = resourcepb.ApplyInput_MODE_COMMIT }},
		{"commit with malformed digest", "INVALID_REQUEST", func(p *resourcepb.ApplyInput) {
			p.Mode, p.IntentDigest = resourcepb.ApplyInput_MODE_COMMIT, new(strings.ToUpper(testApplyDigest))
		}},
		{"commit with wrong scope", "UNSUPPORTED", func(p *resourcepb.ApplyInput) {
			p.Mode, p.IntentDigest = resourcepb.ApplyInput_MODE_COMMIT, new(testApplyDigest)
			p.Reference.Address.Scope[0].Value = "team-b"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := protoApplyRequest(t, in)
			tc.edit(request.GetApply())
			_, err := resourcepb.NewResourceProviderClient(conn).Call(ctx, request)
			needApplyWireCode(t, domainError(err), tc.code)
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("unsafe frame reached provider %d times", calls.Load())
	}
}

type applyLegacyMutator struct{}

func (applyLegacyMutator) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return testApplyCatalog(false), nil
}

func (applyLegacyMutator) Mutate(_ context.Context, in resourcev2.MutationRequest) (resourcev2.Record, error) {
	return testApplyResult(resourcev2.ApplyRequest{
		Reference: in.Reference, Representation: testRepresentation(), Input: in.Input,
	}).Record, nil
}

func TestApplyWireDoesNotSendWritesToOlderProvider(t *testing.T) {
	var writes atomic.Int32
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, payload any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		request := payload.(*resourcepb.Request)
		if request.GetApply() != nil || request.GetMutate() != nil {
			writes.Add(1)
		}
		return next(ctx, request)
	}))
	RegisterServer(server, applyLegacyMutator{})
	client := NewClient(pipe(t, server))
	in := testApplyRequest()
	ctx := acceptedCatalogContext(t.Context(), t, client, in.Route)
	_, err := client.Apply(ctx, in)
	needApplyWireCode(t, err, "UNSUPPORTED")
	in.Mode, in.IntentDigest = resourcev2.ApplyCommit, testApplyDigest
	_, err = client.Apply(ctx, in)
	needApplyWireCode(t, err, "UNSUPPORTED")
	if writes.Load() != 0 {
		t.Fatal("a provider without the trait received an Apply or Mutate frame")
	}
	_, err = client.Mutate(ctx, resourcev2.MutationRequest{Route: in.Route, Reference: in.Reference, Operation: "update", Input: in.Input})
	if err != nil || writes.Load() != 1 {
		t.Fatalf("negotiation broke ordinary mutation: %v", err)
	}
}

func TestApplyWireCannotDecodeAsLegacyMutation(t *testing.T) {
	file := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	for _, message := range file.MessageType {
		if message.GetName() == "Request" {
			message.Field = slices.DeleteFunc(message.Field, func(field *descriptorpb.FieldDescriptorProto) bool {
				return field.GetName() == "apply"
			})
		}
	}
	legacy, err := protodesc.NewFile(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	legacyRequest := legacy.Messages().ByName("Request")
	in := testApplyRequest()
	for _, mode := range []resourcev2.ApplyMode{resourcev2.ApplyPreview, resourcev2.ApplyCommit} {
		in.Mode = mode
		if mode == resourcev2.ApplyCommit {
			in.IntentDigest = testApplyDigest
		}
		request := protoApplyRequest(t, in)
		wire, err := proto.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		needApplyWireCode(t, ValidateWire(wire, legacyRequest), "UNSUPPORTED")
		tolerant := dynamicpb.NewMessage(legacyRequest)
		if err := (proto.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(wire, tolerant); err != nil {
			t.Fatal(err)
		}
		if field := tolerant.WhichOneof(legacyRequest.Oneofs().ByName("operation")); field != nil {
			t.Fatalf("a decoder that drops unknown fields selected %v for %s", field.Name(), mode)
		}
		mutate := request.ProtoReflect().Descriptor().Fields().ByName("mutate").Number()
		mixed := protowire.AppendBytes(protowire.AppendTag(wire, mutate, protowire.BytesType), nil)
		needApplyWireCode(t, ValidateWire(mixed, request.ProtoReflect().Descriptor()), "INVALID_REQUEST")
	}
}

func TestApplyCommitDoesNotRetryLostAcknowledgement(t *testing.T) {
	var catalogs, commits atomic.Int32
	controller := applyWireController(t, func(_ context.Context, _ *struct{}, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
		commits.Add(1)
		return testApplyResult(in), nil
	})
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, payload any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		request := payload.(*resourcepb.Request)
		if request.GetCatalogRequest() != nil && catalogs.Add(1) == 1 {
			return nil, status.Error(codes.Unavailable, "retry the catalog read")
		}
		out, err := next(ctx, payload)
		if err == nil && request.GetApply() != nil {
			return nil, status.Error(codes.Unavailable, "acknowledgement lost after dispatch")
		}
		return out, err
	}))
	RegisterServer(server, controller)
	client := NewClient(pipe(t, server, grpc.WithDefaultServiceConfig(`{
		"methodConfig": [{
			"name": [{"service": "omniview.resource.v2.ResourceProvider", "method": "Call"}],
			"retryPolicy": {"maxAttempts": 2, "initialBackoff": "0.001s", "maxBackoff": "0.001s",
				"backoffMultiplier": 1, "retryableStatusCodes": ["UNAVAILABLE"]}
		}]
	}`)))
	in := testApplyRequest()
	in.Mode, in.IntentDigest = resourcev2.ApplyCommit, testApplyDigest
	ctx := acceptedCatalogContext(t.Context(), t, client, in.Route)
	if catalogs.Load() != 2 {
		t.Fatal("fixture did not exercise a transport with configured retries")
	}
	if _, err := client.Apply(ctx, in); status.Code(err) != codes.Unavailable || commits.Load() != 1 {
		t.Fatalf("commit did not dispatch exactly once with an unknown outcome: %v, commits %d", err, commits.Load())
	}
}

func TestApplyCommitRejectsInvalidAcknowledgement(t *testing.T) {
	controller := applyWireController(t, func(_ context.Context, _ *struct{}, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
		return testApplyResult(in), nil
	})
	for _, tc := range []struct {
		name string
		edit func(*resourcepb.Response)
	}{
		{"legacy mutation result", func(response *resourcepb.Response) {
			response.Result = &resourcepb.Response_Record{Record: response.GetApply().Record}
		}},
		{"changed incarnation", func(response *resourcepb.Response) {
			response.GetApply().Record.Reference.Incarnation = new("new-uid")
		}},
		{"changed representation", func(response *resourcepb.Response) {
			response.GetApply().Record.Representation.Revision = "new-shape"
		}},
		{"missing source revision", func(response *resourcepb.Response) {
			response.GetApply().Record.SourceRevision = nil
		}},
		{"unexpected digest", func(response *resourcepb.Response) {
			response.GetApply().IntentDigest = new(testApplyDigest)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, payload any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				out, err := next(ctx, payload)
				if err == nil && payload.(*resourcepb.Request).GetApply() != nil {
					tc.edit(out.(*resourcepb.Response))
				}
				return out, err
			}))
			RegisterServer(server, controller)
			client := NewClient(pipe(t, server))
			in := testApplyRequest()
			in.Mode, in.IntentDigest = resourcev2.ApplyCommit, testApplyDigest
			_, err := client.Apply(acceptedCatalogContext(t.Context(), t, client, in.Route), in)
			needApplyWireCode(t, err, "INTERNAL")
		})
	}
}

func TestApplyCommitRequiresConsistentStatusDetails(t *testing.T) {
	conflict := &errdetails.ErrorInfo{Domain: resourceErrorDomain, Reason: "CONFLICT"}
	denied := &errdetails.ErrorInfo{Domain: resourceErrorDomain, Reason: "FORBIDDEN"}
	for _, tc := range []struct {
		name    string
		code    codes.Code
		details []protoadapt.MessageV1
		want    string
	}{
		{name: "actual provider rejection", want: "CONFLICT"},
		{"status conflicts with details", codes.Unavailable, []protoadapt.MessageV1{conflict}, "INTERNAL"},
		{"conflicting details", codes.Aborted, []protoadapt.MessageV1{conflict, denied}, "INTERNAL"},
		{"duplicate details", codes.Aborted, []protoadapt.MessageV1{conflict, conflict}, "INTERNAL"},
		{"transport status without provider details", codes.Aborted, nil, "INTERNAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dispatched atomic.Bool
			controller := applyWireController(t, func(_ context.Context, _ *struct{}, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
				dispatched.Store(true)
				if tc.want == "CONFLICT" {
					return resourcev2.ApplyResult{}, resourcev2.NewError("CONFLICT", "The write was rejected.")
				}
				return testApplyResult(in), nil
			})
			replyStatus := status.New(tc.code, "acknowledgement corrupted after dispatch")
			if len(tc.details) > 0 {
				var err error
				replyStatus, err = replyStatus.WithDetails(tc.details...)
				if err != nil {
					t.Fatal(err)
				}
			}
			server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, payload any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				out, err := next(ctx, payload)
				if err == nil && payload.(*resourcepb.Request).GetApply() != nil {
					return nil, replyStatus.Err()
				}
				return out, err
			}))
			RegisterServer(server, controller)
			client := NewClient(pipe(t, server))
			in := testApplyRequest()
			in.Mode, in.IntentDigest = resourcev2.ApplyCommit, testApplyDigest
			_, err := client.Apply(acceptedCatalogContext(t.Context(), t, client, in.Route), in)
			needApplyWireCode(t, err, tc.want)
			if !dispatched.Load() {
				t.Fatal("the test did not reach the commit acknowledgement boundary")
			}
		})
	}
}

func TestApplyClientDiscardsReplyCancelledAfterInvoke(t *testing.T) {
	controller := applyWireController(t, func(_ context.Context, _ *struct{}, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
		return testApplyResult(in), nil
	})
	for _, mode := range []resourcev2.ApplyMode{resourcev2.ApplyPreview, resourcev2.ApplyCommit} {
		t.Run(string(mode), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			received := false
			server := grpc.NewServer()
			RegisterServer(server, controller)
			conn := pipe(t, server, grpc.WithUnaryInterceptor(func(ctx context.Context, method string, request, response any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
				err := invoke(ctx, method, request, response, conn, opts...)
				if err == nil && request.(*resourcepb.Request).GetApply() != nil {
					reply := response.(*envelope)
					received = reply.err == nil && reply.message.(*resourcepb.Response).GetApply() != nil
					cancel()
				}
				return err
			}))
			client := NewClient(conn)
			in := testApplyRequest()
			in.Mode = mode
			code := "CANCELLED"
			if mode == resourcev2.ApplyCommit {
				in.IntentDigest, code = testApplyDigest, "INTERNAL"
			}
			result, err := client.Apply(acceptedCatalogContext(ctx, t, client, in.Route), in)
			needApplyWireCode(t, err, code)
			if !received || result.Record.Body.Kind != "" || result.IntentDigest != "" {
				t.Fatal("the SDK did not discard a successfully received reply after cancellation")
			}
		})
	}
}

type cancelApplyCatalogKey struct{}

type applyCatalogCancelProvider struct{ applied atomic.Bool }

func (p *applyCatalogCancelProvider) Catalog(ctx context.Context, _ resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	if p.applied.Load() {
		if cancel, ok := ctx.Value(cancelApplyCatalogKey{}).(context.CancelFunc); ok {
			cancel()
		}
	}
	return testApplyCatalog(true), nil
}

func (p *applyCatalogCancelProvider) Apply(_ context.Context, in resourcev2.ApplyRequest) (resourcev2.ApplyResult, error) {
	p.applied.Store(true)
	return testApplyResult(in), nil
}

func TestApplyServerDiscardsCommitCancelledByFinalCatalog(t *testing.T) {
	provider := &applyCatalogCancelProvider{}
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, payload any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if payload.(*resourcepb.Request).GetApply() == nil {
			return next(ctx, payload)
		}
		// Cancel only the handler context, not the client or the gRPC transport.
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		return next(context.WithValue(ctx, cancelApplyCatalogKey{}, cancel), payload)
	}))
	RegisterServer(server, provider)
	client := NewClient(pipe(t, server))
	in := testApplyRequest()
	in.Mode, in.IntentDigest = resourcev2.ApplyCommit, testApplyDigest
	result, err := client.Apply(acceptedCatalogContext(t.Context(), t, client, in.Route), in)
	needApplyWireCode(t, err, "INTERNAL")
	if !provider.applied.Load() || result.Record.Body.Kind != "" {
		t.Fatal("expected a dispatched commit with no confirmed result")
	}
}
