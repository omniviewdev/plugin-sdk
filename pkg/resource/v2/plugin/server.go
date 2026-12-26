package plugin

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"
)

// GRPCPlugin exposes a resource provider through HashiCorp's gRPC plugin transport.
type GRPCPlugin struct {
	goplugin.NetRPCUnsupportedPlugin

	Impl             resourcev2.Provider
	SettingsProvider pkgsettings.Provider
	// OwnerID is the installed identity, not the canonical resource provider.
	// Without it the optional extension service is not registered.
	OwnerID string

	// connections binds the delegation of an action that runs on another plugin's
	// connection. BindConnections sets it before Serve.
	connections ConnectionBinder
}

// GRPCServer registers resource services with the plugin's gRPC server.
func (p *GRPCPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	register(s, p.Impl, p.SettingsProvider, p.connections)
	registerRelatedOwner(s, p)
	return nil
}

// GRPCClient constructs the remote resource provider client.
func (p *GRPCPlugin) GRPCClient(_ context.Context, _ *goplugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return NewClient(c), nil
}

// ServerOptions bounds incoming and outgoing resource frames.
func ServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.MaxRecvMsgSize(MaxWireBytes),
		grpc.MaxSendMsgSize(MaxWireBytes),
		grpc.MethodMaxRecvMsgSize(resourcepb.ResourceSources_Open_FullMethodName, 256<<10),
		grpc.MethodPartialMessageReadTimeout(resourcepb.ResourceSources_Open_FullMethodName, 5*time.Second),
		grpc.MethodMaxRecvMsgSize(relatedSourcesMethod, relatedRequestBytes),
		grpc.MethodMaxRecvMsgSize(readRelatedMethod, relatedRequestBytes),
		grpc.MethodPartialMessageReadTimeout(relatedSourcesMethod, relatedTimeout),
		grpc.MethodPartialMessageReadTimeout(readRelatedMethod, relatedTimeout),
		// The signals wire holds a message to its own cap, and gRPC refuses a longer one from its announced length.
		grpc.MethodMaxRecvMsgSize(signalspb.SignalsPlugin_Describe_FullMethodName, signals.MaxWireMessageBytes),
		grpc.MethodMaxRecvMsgSize(signalspb.SignalsPlugin_Query_FullMethodName, signals.MaxWireMessageBytes),
		grpc.MethodMaxRecvMsgSize(signalspb.SignalsPlugin_Configure_FullMethodName, signals.MaxWireMessageBytes),
		grpc.MethodMaxRecvMsgSize(signalspb.SignalsPlugin_FindSources_FullMethodName, signals.MaxWireMessageBytes),
		// Open is a stream, and the cap holds for each message of it.
		grpc.MethodMaxRecvMsgSize(signalspb.SignalsPlugin_Open_FullMethodName, signals.MaxWireMessageBytes),
	}
}

// RegisterServer registers resource services without a settings provider.
func RegisterServer(s *grpc.Server, p resourcev2.Provider) { register(s, p, nil, nil) }

type server struct {
	resourcepb.UnimplementedResourceProviderServer

	impl       resourcev2.Provider
	settings   pkgsettings.Provider
	operations operationRegistry
	catalog    atomic.Pointer[serverCatalog]
	// connections binds a delegated action's token to its call. Nil refuses such actions.
	connections ConnectionBinder
	delegations delegations
}

func register(s *grpc.Server, p resourcev2.Provider, settings pkgsettings.Provider, connections ConnectionBinder) {
	desc := resourcepb.ResourceProvider_ServiceDesc
	desc.Methods = []grpc.MethodDesc{{
		MethodName: rpcCallMethod,
		Handler: func(
			srv any,
			ctx context.Context,
			dec func(any) error,
			interceptor grpc.UnaryServerInterceptor,
		) (any, error) {
			return callHandler(ctx, srv, dec, interceptor)
		},
	}}
	owner := &server{impl: p, settings: settings, connections: connections}
	s.RegisterService(&desc, owner)
	registerAncillary(s, owner)
	registerSources(s, owner)
}

func callHandler(
	ctx context.Context,
	srv any,
	dec func(any) error,
	interceptor grpc.UnaryServerInterceptor,
) (any, error) {
	req := &resourcepb.Request{}
	e := &envelope{message: req}
	if err := dec(e); err != nil {
		return nil, rpcError(invalid("malformed resource request"))
	}
	if e.err != nil {
		return nil, rpcError(e.err)
	}
	handler := func(ctx context.Context, r any) (any, error) {
		owner, ownerOK := srv.(*server)
		request, requestOK := r.(*resourcepb.Request)
		if !ownerOK || !requestOK {
			return nil, rpcError(invalid("invalid resource handler input"))
		}
		return owner.Call(ctx, request)
	}
	if interceptor == nil {
		return handler(ctx, req)
	}
	return interceptor(
		ctx,
		req,
		&grpc.UnaryServerInfo{Server: srv, FullMethod: resourcepb.ResourceProvider_Call_FullMethodName},
		handler,
	)
}

func (s *server) Call(ctx context.Context, r *resourcepb.Request) (*resourcepb.Response, error) {
	if r.GetVersion() != contract.ResourceWire {
		return nil, rpcError(unsupported("unsupported resource wire version"))
	}
	var err error
	ctx, err = incomingSession(ctx, s.settings)
	if err != nil {
		return nil, rpcError(err)
	}
	switch r.Operation.(type) {
	case *resourcepb.Request_Get,
		*resourcepb.Request_Enumerate,
		*resourcepb.Request_NativeQuery,
		*resourcepb.Request_Mutate:
		if routeErr := s.checkCatalogRoute(ctx, finiteRoute(r)); routeErr != nil {
			return nil, rpcErrorContext(ctx, "call", s.classify(routeErr))
		}
	}
	out, err := s.dispatch(ctx, r)
	switch r.Operation.(type) {
	case *resourcepb.Request_Get,
		*resourcepb.Request_Enumerate,
		*resourcepb.Request_NativeQuery,
		*resourcepb.Request_Mutate:
		if fenceErr := s.checkCatalogRoute(ctx, finiteRoute(r)); fenceErr != nil {
			return nil, rpcErrorContext(ctx, "call", s.classify(fenceErr))
		}
	}
	if err != nil {
		return nil, rpcErrorContext(ctx, "call", s.classify(err))
	}
	out.Version = contract.ResourceWire
	if out.Result == nil {
		// Version-only catalog confirmation has no declarations to project.
		return out, nil
	}
	if !announcesDerivedFacts(ctx) {
		withoutDerivedFacts(out)
	} else {
		fitDerivedFacts(ctx, out)
	}
	if !announcesEnvironmentIdentity(ctx) {
		withoutEnvironmentIdentity(out)
	}
	if !announcesHistoryDeclarations(ctx) {
		if announcesFeature(ctx, resourcev2.FeatureAgentValues) {
			hideSensitiveFromAgents(out)
		}
		withoutHistoryDeclarations(out)
	}
	if !announcesLinkKeys(ctx) {
		withoutLinkKeys(out)
	}
	withoutUnreadKinds(out, linkKindsOf(ctx))
	if !announcesFeature(ctx, resourcev2.FeatureCatalogUnread) {
		withoutCatalogUnread(out)
	}
	if !announcesFeature(ctx, resourcev2.FeaturePointReads) {
		withoutPointReads(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureSearchMetadata) {
		withoutSearchMetadata(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureDeletesContents) {
		withoutDeletesContents(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureTypePlural) {
		withoutTypePlural(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureTypePresentation) {
		withoutTypePresentation(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureStatusConditions) {
		withoutStatusConditions(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureConditionsWithoutStatus) {
		withoutConditionsWithoutStatus(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureAgentValues) {
		withoutAgentValues(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureMutationDryRun) {
		withoutMutationDryRun(out)
	}
	if !announcesFeature(ctx, resourcev2.FeatureMutationPatch) {
		withoutMutationPatch(out)
	}
	if err = responseError(out, nil); err != nil {
		if r.GetAction() != nil && !r.GetAction().GetDryRun() {
			err = invalidActionResponse(err)
		}
		return nil, rpcError(err)
	}
	return out, nil
}

func (s *server) classify(err error) (out error) {
	out = err
	defer func() {
		if recover() != nil {
			out = resourcev2.NewError("INTERNAL", "resource error classification failed")
		}
	}()
	if err == nil {
		return nil
	}
	var typed *resourcev2.ResourceOperationError
	if errors.As(err, &typed) {
		return err
	}
	if c, ok := s.impl.(resourcev2.ErrorClassifier); ok {
		if classified := c.ClassifyError(err); classified != nil {
			return actionoutcome.PreserveUnknown(err, classified)
		}
	}
	return err
}

func (s *server) dispatch(ctx context.Context, r *resourcepb.Request) (*resourcepb.Response, error) {
	switch op := r.Operation.(type) {
	case *resourcepb.Request_Features:
		return s.dispatchFeatures(ctx)
	case *resourcepb.Request_CatalogRequest:
		return s.dispatchCatalog(ctx, op)
	case *resourcepb.Request_Get:
		return s.dispatchGet(ctx, op)
	case *resourcepb.Request_Enumerate:
		return s.dispatchEnumerate(ctx, op)
	case *resourcepb.Request_NativeQuery:
		return s.dispatchNativeQuery(ctx, op)
	case *resourcepb.Request_Mutate:
		return s.dispatchMutate(ctx, op)
	case *resourcepb.Request_Action:
		return s.dispatchAction(ctx, op)
	case *resourcepb.Request_Connection:
		p, err := s.connection(ctx, op.Connection)
		if err != nil {
			return nil, err
		}
		return &resourcepb.Response{Result: &resourcepb.Response_Connection{Connection: p}}, nil
	default:
		return nil, invalid("missing resource operation")
	}
}

// Features are the traits of the provider this transport serves, as a plugin's description of itself states them: what
// the provider has, before anything a host's call adds or withholds. It starts no client.
func (p *GRPCPlugin) Features(ctx context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.DetectFeatures(ctx, p.Impl)
}

func (s *server) dispatchFeatures(ctx context.Context) (*resourcepb.Response, error) {
	out := &resourcepb.Response{}
	features, err := resourcev2.DetectFeatures(ctx, s.impl)
	if err != nil {
		return nil, err
	}
	_, previews := s.impl.(resourcev2.ActionPreviewer)
	features = serverFeatures(ctx, features, previews)
	p := &resourcepb.FeatureSet{Traits: make([]string, len(features.Traits))}
	for i, trait := range features.Traits {
		p.Traits[i] = string(trait)
	}
	out.Result = &resourcepb.Response_Features{Features: p}
	return out, nil
}

func (s *server) dispatchCatalog(ctx context.Context, op *resourcepb.Request_CatalogRequest) (*resourcepb.Response, error) {
	out := &resourcepb.Response{}
	in, err := resourcev2.FromProtoCatalogRequest(op.CatalogRequest)
	if err != nil {
		return nil, err
	}
	if provider, ok := s.impl.(resourcev2.ImmutableCatalogProvider); ok && !in.Refresh {
		if offer := catalogOffer(ctx); offer != "" {
			return s.confirmCatalog(ctx, provider, in, offer)
		}
	}
	value, err := s.impl.Catalog(ctx, in)
	if err != nil {
		return nil, err
	}
	if err = resourcev2.ValidateProviderCatalog(ctx, s.impl, value); err != nil {
		return nil, err
	}
	p, err := resourcev2.ToProtoCatalog(value)
	if err != nil {
		return nil, err
	}
	out.Result = &resourcepb.Response_Catalog{Catalog: p}
	return out, nil
}

// finiteServerOperation decodes only after the handler checks interface support,
// then retains the admission descriptor through dispatch and result validation.
func finiteServerOperation[P, I, O any](
	ctx context.Context,
	s *server,
	input P,
	decode func(P) (I, error),
	dispatch func(context.Context, I) (O, error),
	encode func(O) (*resourcepb.Response, error),
) (*resourcepb.Response, error) {
	in, err := decode(input)
	if err != nil {
		return nil, err
	}
	descriptor, err := resourcev2.AdmitOperation(ctx, s.impl, in)
	if err != nil {
		return nil, err
	}
	value, err := dispatch(ctx, in)
	if err != nil {
		return nil, err
	}
	if value, err = resourcev2.AdmitOperationResult(ctx, in, value, descriptor); err != nil {
		return nil, err
	}
	return encode(value)
}

func encodeRecordResponse(value resourcev2.Record) (*resourcepb.Response, error) {
	p, err := resourcev2.ToProtoRecord(value)
	if err != nil {
		return nil, err
	}
	return &resourcepb.Response{Result: &resourcepb.Response_Record{Record: p}}, nil
}

func encodePageResponse(value resourcev2.SourcePage) (*resourcepb.Response, error) {
	p, err := resourcev2.ToProtoSourcePage(value)
	if err != nil {
		return nil, err
	}
	return &resourcepb.Response{Result: &resourcepb.Response_Page{Page: p}}, nil
}

func encodeValueResponse(value resourcev2.Value) (*resourcepb.Response, error) {
	p, err := resourcev2.ToProtoValue(value)
	if err != nil {
		return nil, err
	}
	return &resourcepb.Response{Result: &resourcepb.Response_Value{Value: p}}, nil
}

func (s *server) dispatchGet(ctx context.Context, op *resourcepb.Request_Get) (*resourcepb.Response, error) {
	provider, ok := s.impl.(resourcev2.Getter)
	if !ok {
		return nil, unsupported("Get unsupported")
	}
	return finiteServerOperation(ctx, s, op.Get, resourcev2.FromProtoGetRequest,
		provider.Get, encodeRecordResponse)
}

func (s *server) dispatchEnumerate(
	ctx context.Context,
	op *resourcepb.Request_Enumerate,
) (*resourcepb.Response, error) {
	provider, ok := s.impl.(resourcev2.Enumerator)
	if !ok {
		return nil, unsupported("Enumerate unsupported")
	}
	return finiteServerOperation(ctx, s, op.Enumerate, resourcev2.FromProtoEnumerateRequest,
		provider.Enumerate, encodePageResponse)
}

func (s *server) dispatchNativeQuery(
	ctx context.Context,
	op *resourcepb.Request_NativeQuery,
) (*resourcepb.Response, error) {
	provider, ok := s.impl.(resourcev2.NativeQuerier)
	if !ok {
		return nil, unsupported("NativeQuery unsupported")
	}
	return finiteServerOperation(ctx, s, op.NativeQuery, resourcev2.FromProtoNativeQueryRequest,
		provider.NativeQuery, encodePageResponse)
}

// dispatchMutate is the one path of a write, of a dry run and of a patch, and they never meet: a request with
// dry_run set goes to the provider's MutateDryRun and never to its Mutate, whatever else the provider implements,
// and only for a host that announced mutationDryRun and a capability that declares it; a request with a patch goes
// to its MutatePatch and never to its Mutate, and only for a host that announced mutationPatch and a capability
// that declares it. A dry run of a patch is a dry run: it goes to MutateDryRun, and needs both.
func (s *server) dispatchMutate(ctx context.Context, op *resourcepb.Request_Mutate) (*resourcepb.Response, error) {
	if err := checkAnnouncedMutationPatch(ctx, op.Mutate); err != nil {
		return nil, err
	}
	if op.Mutate.GetDryRun() {
		if err := checkAnnouncedMutationDryRun(ctx, op.Mutate); err != nil {
			return nil, err
		}
		provider, ok := s.impl.(resourcev2.DryRunMutator)
		if !ok {
			return nil, unsupported("MutateDryRun unsupported")
		}
		return finiteServerOperation(ctx, s, op.Mutate, resourcev2.FromProtoMutationRequest,
			provider.MutateDryRun, encodeRecordResponse)
	}
	if len(op.Mutate.GetPatch()) != 0 {
		provider, ok := s.impl.(resourcev2.PatchMutator)
		if !ok {
			return nil, unsupported("MutatePatch unsupported")
		}
		return finiteServerOperation(ctx, s, op.Mutate, resourcev2.FromProtoMutationRequest,
			provider.MutatePatch, encodeRecordResponse)
	}
	provider, ok := s.impl.(resourcev2.Mutator)
	if !ok {
		return nil, unsupported("Mutate unsupported")
	}
	return finiteServerOperation(ctx, s, op.Mutate, resourcev2.FromProtoMutationRequest,
		provider.Mutate, encodeRecordResponse)
}

// admitRevision refuses a request pinned to a revision for a provider that does not state FeatureActionRevision: it
// would write whatever the object is at.
func (s *server) admitRevision(ctx context.Context, in resourcev2.ActionRequest) error {
	if in.ExpectedRevision == nil {
		return nil
	}
	features, err := resourcev2.DetectFeatures(ctx, s.impl)
	if err != nil {
		return err
	}
	if !features.Has(resourcev2.FeatureActionRevision) {
		return unsupported("action revisions are not supported")
	}
	return nil
}

// dispatchActionPreview answers a dry run. It is the one path a dry run takes: it calls
// the provider's PreviewAction and never its Action, whatever else the provider
// implements, and it answers only a host that announced actionPreview, for an action
// whose pinned descriptor declares a preview. A preview changes nothing, so no error
// of it is an unknown outcome.
func (s *server) dispatchActionPreview(
	ctx context.Context,
	op *resourcepb.Request_Action,
) (*resourcepb.Response, error) {
	if !announcesActionPreview(ctx) {
		return nil, unsupported("action preview unsupported")
	}
	provider, ok := s.impl.(resourcev2.ActionPreviewer)
	if !ok {
		return nil, unsupported("PreviewAction unsupported")
	}
	if op.Action.GetOperationId() != "" {
		return nil, invalid("a dry run carries no operation id")
	}
	if len(op.Action.GetDelegationToken()) != 0 {
		return nil, invalid("a dry run carries no delegation token")
	}
	in, err := resourcev2.FromProtoActionRequest(op.Action)
	if err != nil {
		return nil, err
	}
	if err = checkDispatchPin(in); err != nil {
		return nil, err
	}
	if err = s.admitRevision(ctx, in); err != nil {
		return nil, err
	}
	if err = s.checkActionRoute(ctx, actionRoute(op.Action)); err != nil {
		return nil, err
	}
	admit := in
	admit.ExpectedDescriptor = nil // The resolver below checks the actual pin against both declarations.
	if _, err = resourcev2.AdmitOperation(ctx, s.impl, admit); err != nil {
		return nil, err
	}
	descriptor, err := resourcev2.ResolveAdvertisedActionDescriptor(ctx, s.impl, in, false)
	if err != nil {
		return nil, err
	}
	if descriptor == nil || descriptor.Preview != sdkaction.PreviewDryRun {
		return nil, unsupported("action does not declare a preview")
	}
	run, err := s.operations.start(ctx, "", descriptor)
	if err != nil {
		return nil, err
	}
	defer func() { _ = run.end() }() // Releases the deadline when the provider panics.
	preview, err := provider.PreviewAction(run.ctx, in)
	if cause := run.end(); err != nil {
		return nil, finiteActionFailure(cause, err)
	}
	if err = resourcev2.ValidateActionPreview(preview); err != nil {
		return nil, err
	}
	if err = s.checkActionRoute(ctx, op.Action.GetRoute()); err != nil {
		return nil, err
	}
	// An older host refuses a preview with a member it does not know, and any host takes a revision to mean that the
	// run can be held to it, which a provider that does not state the feature cannot do.
	if !announcesFeature(ctx, resourcev2.FeatureActionRevision) {
		preview.Revision = ""
	} else if preview.Revision != "" {
		features, detected := resourcev2.DetectFeatures(ctx, s.impl)
		if detected != nil {
			return nil, detected
		}
		if !features.Has(resourcev2.FeatureActionRevision) {
			preview.Revision = ""
		}
	}
	raw, err := preview.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return &resourcepb.Response{Result: &resourcepb.Response_PreviewJson{PreviewJson: raw}}, nil
}

func (s *server) dispatchAction(ctx context.Context, op *resourcepb.Request_Action) (*resourcepb.Response, error) {
	if op.Action.GetDryRun() {
		return s.dispatchActionPreview(ctx, op)
	}
	provider, ok := s.impl.(resourcev2.Actioner)
	if !ok {
		return nil, unsupported("Action unsupported")
	}
	in, err := resourcev2.FromProtoActionRequest(op.Action)
	if err != nil {
		return nil, err
	}
	if err = checkDispatchPin(in); err != nil {
		return nil, err
	}
	if err = s.admitRevision(ctx, in); err != nil {
		return nil, err
	}
	if err = s.checkActionRoute(ctx, actionRoute(op.Action)); err != nil {
		return nil, err
	}
	admit := in
	admit.ExpectedDescriptor = nil // The resolver below checks the actual pin against both declarations.
	if _, err = resourcev2.AdmitOperation(ctx, s.impl, admit); err != nil {
		return nil, err
	}
	descriptor, err := resourcev2.ResolveAdvertisedActionDescriptor(ctx, s.impl, in, false)
	if err != nil {
		return nil, err
	}
	run, err := s.operations.start(ctx, in.OperationID, descriptor)
	if err != nil {
		return nil, err
	}
	defer func() { _ = run.end() }() // Releases the ID when binding fails or the provider panics.
	actionCtx, release, err := s.bindDelegation(run.ctx, in, descriptor)
	if err != nil {
		return nil, err
	}
	defer release()
	// The binding owns its copy. Neither the provider nor its handler receives
	// the bearer; the controller recognizes this operation by its private marker.
	clear(in.DelegationToken)
	in.DelegationToken = nil
	value, err := provider.Action(actionCtx, in)
	if cause := run.end(); err != nil && !actionoutcome.IsUnknown(err) {
		err = finiteActionFailure(cause, err)
	}
	var out *resourcepb.Response
	if err == nil {
		if err = resourcev2.ValidateResolvedActionOutput(descriptor, value); err == nil {
			out, err = encodeValueResponse(value)
		}
		if err != nil {
			err = invalidActionResponse(err)
		}
	}
	if fenceErr := s.checkActionRoute(ctx, actionRoute(op.Action)); fenceErr != nil {
		return nil, actionoutcome.MarkUnknown(fenceErr)
	}
	return out, err
}

func invalidActionResponse(err error) error {
	return actionoutcome.MarkUnknown(&resourcev2.ResourceOperationError{
		Code: "INTERNAL", Message: "Action returned an invalid result.", Err: err,
	})
}
