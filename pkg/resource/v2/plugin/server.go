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
	if e.err != nil { // Such as a member of a later release. Nothing was dispatched.
		return nil, rpcError(actionoutcome.MarkRefused(e.err))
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
	write := isWrite(r)
	// What refuses a write before it is dispatched proves that nothing was written.
	refused := func(err error) error {
		if write {
			return actionoutcome.MarkRefused(err)
		}
		return err
	}
	if r.GetVersion() != contract.ResourceWire {
		return nil, rpcError(refused(unsupported("unsupported resource wire version")))
	}
	var err error
	ctx, err = incomingSession(ctx, s.settings)
	if err != nil {
		return nil, rpcError(refused(err))
	}
	switch r.Operation.(type) {
	case *resourcepb.Request_Get,
		*resourcepb.Request_Enumerate,
		*resourcepb.Request_NativeQuery,
		*resourcepb.Request_Write,
		*resourcepb.Request_Mutate:
		if s.began(r) { // Its first answer comes back. A refusal would be read as proof that nothing was written.
			break
		}
		// Asked again after the check: the same run can have begun by another call meanwhile.
		if routeErr := s.checkCatalogRoute(ctx, finiteRoute(r)); routeErr != nil && !s.began(r) {
			return nil, rpcErrorContext(ctx, "call", refused(s.classify(routeErr)))
		}
	}
	out, err := s.dispatch(ctx, r)
	switch r.Operation.(type) {
	case *resourcepb.Request_Get,
		*resourcepb.Request_Enumerate,
		*resourcepb.Request_NativeQuery,
		*resourcepb.Request_Write,
		*resourcepb.Request_Mutate:
		// How a write ended stays what it was when the catalog moved meanwhile.
		if write {
			break
		}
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
	if !announcesFeature(ctx, resourcev2.FeatureWrites) {
		withoutWrites(out)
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
	if !announcesFeature(ctx, resourcev2.FeatureLeavingField) {
		withoutLeavingField(out)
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
		if r.GetAction() != nil && !r.GetAction().GetDryRun() && !r.GetAction().GetPlan() {
			err = invalidActionResponse(err)
		}
		return nil, rpcError(err)
	}
	return out, nil
}

// isWrite reports whether a call changes something where it succeeds: a mutation, or an action that is no dry run and
// no plan.
func isWrite(r *resourcepb.Request) bool {
	switch op := r.GetOperation().(type) {
	case *resourcepb.Request_Mutate:
		return !op.Mutate.GetDryRun()
	case *resourcepb.Request_Write:
		return true
	case *resourcepb.Request_Action:
		return !op.Action.GetDryRun() && !op.Action.GetPlan()
	default:
		return false
	}
}

func (s *server) classify(err error) (out error) {
	out = err
	defer func() {
		if recover() != nil {
			out = actionoutcome.Preserve(err, resourcev2.NewError("INTERNAL", "resource error classification failed"))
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
			return actionoutcome.Preserve(err, classified)
		}
	}
	return err
}

// answered is what a write handler answered, classified and marked for the host.
func (s *server) answered(err error) error {
	classified := s.classify(err)
	return actionoutcome.Answered(classified, resourcev2.ErrorCode(classified))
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
	case *resourcepb.Request_Write:
		return s.dispatchWrite(ctx, op.Write)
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
			return nil, actionoutcome.MarkRefused(unsupported("MutatePatch unsupported"))
		}
		return s.write(ctx, op.Mutate, provider.MutatePatch)
	}
	provider, ok := s.impl.(resourcev2.Mutator)
	if !ok {
		return nil, actionoutcome.MarkRefused(unsupported("Mutate unsupported"))
	}
	return s.write(ctx, op.Mutate, provider.Mutate)
}

// write dispatches a mutation that writes. What fails before the provider is asked proves that nothing was written;
// what fails after it answered a record, in checking or encoding it, does not say how the write ended.
func (s *server) write(
	ctx context.Context,
	input *resourcepb.MutationInput,
	mutate func(context.Context, resourcev2.MutationRequest) (resourcev2.Record, error),
) (*resourcepb.Response, error) {
	asked, written := false, false
	out, err := finiteServerOperation(ctx, s, input, resourcev2.FromProtoMutationRequest,
		func(ctx context.Context, in resourcev2.MutationRequest) (resourcev2.Record, error) {
			asked = true
			record, err := mutate(ctx, in)
			if err != nil {
				return record, s.answered(err)
			}
			written = true
			return record, nil
		}, encodeRecordResponse)
	switch {
	case err == nil:
		return out, nil
	case written:
		return nil, actionoutcome.MarkUnknown(err)
	case !asked:
		return nil, actionoutcome.MarkRefused(err)
	}
	return nil, err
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
	if op.Action.GetPlan() {
		return s.dispatchActionPlan(ctx, op)
	}
	if op.Action.GetDryRun() {
		return s.dispatchActionPreview(ctx, op)
	}
	asked := false
	out, err := s.runAction(ctx, op, &asked)
	// What fails before the provider is asked proves that nothing was written.
	if err != nil && !asked {
		err = actionoutcome.MarkRefused(err)
	}
	return out, err
}

const (
	// maxPlanDuration bounds a plan: a person waits for it.
	maxPlanDuration = 30 * time.Second
	codeInternal    = "INTERNAL"
)

// dispatchActionPlan answers the plan of an action that accepts chosen objects. It is the one path a plan takes: it
// calls the provider's PlanAction and never its Action, under a borrowed connection that reads and writes nothing, and
// it answers only a host that announced actionPlan. A plan changes nothing, so no error of it is an unknown outcome.
func (s *server) dispatchActionPlan(ctx context.Context, op *resourcepb.Request_Action) (*resourcepb.Response, error) {
	if !announcesFeature(ctx, resourcev2.FeatureActionPlan) {
		return nil, unsupported("action plans unsupported")
	}
	provider, ok := s.impl.(resourcev2.ActionPlanner)
	if !ok {
		return nil, unsupported("PlanAction unsupported")
	}
	if op.Action.GetDryRun() || op.Action.GetOperationId() != "" || op.Action.ExpectedRevision != nil {
		return nil, invalid("a plan is no run: it carries no dry run, operation id or revision")
	}
	in, err := resourcev2.FromProtoActionRequest(op.Action)
	if err != nil {
		return nil, err
	}
	if err = checkDispatchPin(in); err != nil {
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
	if err = resourcev2.CheckActionChosen(in, descriptor); err != nil {
		return nil, err
	}
	deadline, cancel := context.WithTimeout(ctx, maxPlanDuration)
	defer cancel()
	run, err := s.operations.start(deadline, "", descriptor)
	if err != nil {
		return nil, err
	}
	defer func() { _ = run.end() }() // Releases the deadline when binding fails or the provider panics.
	planCtx, release, err := s.bindDelegation(run.ctx, in, descriptor, true)
	if err != nil {
		return nil, err
	}
	defer release()
	clear(in.DelegationToken)
	in.DelegationToken = nil
	plan, err := provider.PlanAction(planCtx, in)
	if cause := run.end(); err != nil {
		return nil, finiteActionFailure(cause, err)
	}
	encoded, err := resourcev2.ToProtoActionPlan(plan)
	if err != nil {
		return nil, &resourcev2.ResourceOperationError{
			Code: codeInternal, Message: "Action returned an invalid plan.", Err: err,
		}
	}
	// The route is the owner's, which no catalog of this plugin holds: there is nothing of it to hold the answer to.
	return &resourcepb.Response{Result: &resourcepb.Response_Plan{Plan: encoded}}, nil
}

// runAction admits and runs a finite action, and sets asked once the provider may have written.
func (s *server) runAction(
	ctx context.Context, op *resourcepb.Request_Action, asked *bool,
) (*resourcepb.Response, error) {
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
	// The host writes what was planned: the provider is never asked to run it.
	if descriptor != nil && descriptor.Accepts != nil {
		return nil, unsupported("action is planned, and has no run")
	}
	if len(in.Chosen) != 0 {
		return nil, invalid("chosen objects belong to a plan")
	}
	run, err := s.operations.start(ctx, in.OperationID, descriptor)
	if err != nil {
		// The run that holds this ID may be writing: nothing is proven.
		*asked = true
		return nil, err
	}
	defer func() { _ = run.end() }() // Releases the ID when binding fails or the provider panics.
	actionCtx, release, err := s.bindDelegation(run.ctx, in, descriptor, false)
	if err != nil {
		return nil, err
	}
	defer release()
	// The binding owns its copy. Neither the provider nor its handler receives
	// the bearer; the controller recognizes this operation by its private marker.
	clear(in.DelegationToken)
	in.DelegationToken = nil
	*asked = true
	value, err := provider.Action(actionCtx, in)
	// No catalog fence follows: how the action ended stays what it was when the catalog moved meanwhile.
	return s.actionAnswer(run.end(), descriptor, value, err)
}

// actionAnswer is what a finite action answers for what its provider returned, cause being why its context ended.
func (s *server) actionAnswer(
	cause error, descriptor *sdkaction.Descriptor, value resourcev2.Value, err error,
) (*resourcepb.Response, error) {
	if err != nil {
		if !actionoutcome.IsUnknown(err) {
			err = actionoutcome.Preserve(err, finiteActionFailure(cause, err))
		}
		return nil, s.answered(err)
	}
	if err = resourcev2.ValidateResolvedActionOutput(descriptor, value); err != nil {
		return nil, invalidActionResponse(err)
	}
	out, err := encodeValueResponse(value)
	if err != nil {
		return nil, invalidActionResponse(err)
	}
	return out, nil
}

func invalidActionResponse(err error) error {
	return actionoutcome.MarkUnknown(&resourcev2.ResourceOperationError{
		Code: "INTERNAL", Message: "Action returned an invalid result.", Err: err,
	})
}
