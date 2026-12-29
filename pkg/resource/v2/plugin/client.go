package plugin

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"

	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// Client adapts remote resource operations to domain interfaces. Its method set
// does not imply optional provider support; negotiate Features before using it.
type Client struct {
	conn        grpc.ClientConnInterface
	featureMode atomic.Uint32
	features    atomic.Pointer[resourcev2.FeatureSet]
	catalog     atomic.Pointer[clientCatalog]
	duties      atomic.Pointer[[]resourcev2.Feature]
}

// NewClient binds resource operations to an existing gRPC connection.
func NewClient(c grpc.ClientConnInterface) *Client { return &Client{conn: c} }

// Announce tells the plugin, with every call from now on, that the host does what these features ask of it. They are
// the features that give a host a duty, and a host names one where it does that duty:
//   - FeatureActivityRun: it takes ActivityPresentation.Run out of every event before it records or passes one on.
//   - FeatureActionFormHints: a form shows the defaults that a run fills in, and pins them as they are written.
//   - FeatureActionPlan: it asks for the plan of an action that accepts chosen objects, shows it and writes it.
//   - FeatureConnectionTarget: it does not go on by itself with a connection whose Target changed.
//   - FeatureConnectionAccepted: it holds a connection that answered NewReplaced until a person has answered, and gives
//     the name in the answer to the start that follows.
//   - FeatureConnectionUnpromptedSignIn: it starts by itself only after a sign-in was proven good, compares the value
//     among the connections of one plugin, and neither shows nor records it.
//
// The SDK announces every other feature itself, and none of these: a host that only raises its SDK is sent none of
// their members. One that comes all the same is dropped before the host sees it. Call Announce before the first call to
// the plugin, since what was read before is not read again. A second call
// adds to the first. Any other feature is ignored.
func (c *Client) Announce(features ...resourcev2.Feature) {
	for {
		before := c.duties.Load()
		var duties []resourcev2.Feature
		if before != nil {
			duties = slices.Clone(*before)
		}
		for _, feature := range features {
			if slices.Contains(dutyFeatures, feature) && !slices.Contains(duties, feature) {
				duties = append(duties, feature)
			}
		}
		if c.duties.CompareAndSwap(before, &duties) {
			return
		}
	}
}

func (c *Client) announces(feature resourcev2.Feature) bool {
	duties := c.duties.Load()
	return duties != nil && slices.Contains(*duties, feature)
}

// announced is ctx with the features this client announces.
func (c *Client) announced(ctx context.Context) context.Context {
	if duties := c.duties.Load(); duties != nil {
		return announceFeatureExtensions(ctx, *duties...)
	}
	return announceFeatureExtensions(ctx)
}

// received drops from a decoded result the members of a connection that this client did not ask for.
func (c *Client) received(out any) {
	target := c.announces(resourcev2.FeatureConnectionTarget)
	unprompted := c.announces(resourcev2.FeatureConnectionUnpromptedSignIn)
	if target && unprompted {
		return
	}
	drop := func(connection *types.Connection) {
		if !target {
			connection.Target = ""
		}
		if !unprompted {
			connection.UnpromptedSignIn = ""
		}
	}
	switch v := out.(type) {
	case *types.Connection:
		drop(v)
	case *[]types.Connection:
		for i := range *v {
			drop(&(*v)[i])
		}
	case *types.ConnectionStatus:
		if v.Connection != nil {
			drop(v.Connection)
		}
	}
}

func (c *Client) call(
	ctx context.Context, r *resourcepb.Request, opts ...grpc.CallOption,
) (*resourcepb.Response, error) {
	finiteOrCatalog := r.GetCatalogRequest() != nil || r.GetGet() != nil || r.GetEnumerate() != nil ||
		r.GetNativeQuery() != nil || r.GetMutate() != nil || r.GetWrite() != nil
	if finiteOrCatalog && c.featureMode.Load() == 0 {
		if _, err := c.negotiateFeatures(ctx); err != nil {
			return nil, unsent(err)
		}
	}
	var err error
	ctx, err = outgoingSession(c.announced(ctx))
	if err != nil {
		return nil, unsent(err)
	}
	r.Version = contract.ResourceWire
	out := &resourcepb.Response{}
	e := &envelope{message: out}
	opts = append(opts, grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
	if err = c.conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, r, e, opts...); err != nil {
		err = domainError(err)
		// An error with a classification is the plugin's answer, marked by the plugin where the write came before
		// it. Any other is of the transport, which does not say how far the call came.
		var answered *resourcev2.ResourceOperationError
		if isWrite(r) && !errors.As(err, &answered) {
			err = actionoutcome.MarkUnknown(err)
		}
		return nil, err
	}
	err = e.err
	if err == nil && out.GetVersion() != contract.ResourceWire {
		err = unsupported("unsupported response wire version")
	}
	if err != nil {
		if isWrite(r) {
			err = actionoutcome.MarkUnknown(err)
		}
		return nil, err
	}
	return out, nil
}

// Catalog discovers the provider's catalog for the explicit route.
func (c *Client) Catalog(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return c.readCatalog(ctx, in, "")
}

// A source needs one descriptor, not an owned copy of every type. Only
// internal admission may borrow a descriptor from the immutable reply.
func (c *Client) readCatalog(
	ctx context.Context, in resourcev2.CatalogRequest, sourceType string,
) (resourcev2.Catalog, error) {
	p, err := resourcev2.ToProtoCatalogRequest(in)
	if err != nil {
		return resourcev2.Catalog{}, err
	}
	r := &resourcepb.Request{Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: p}}
	out, previous, token, err := c.requestCatalog(ctx, in, r)
	if err != nil {
		return resourcev2.Catalog{}, err
	}
	if out.Result == nil && previous != nil && token == previous.token {
		return catalogResult(previous.value, sourceType), nil
	}
	if out.GetCatalog() == nil {
		return resourcev2.Catalog{}, invalid("unexpected response result")
	}
	catalog, err := resourcev2.FromProtoCatalog(out.GetCatalog())
	if err != nil {
		return resourcev2.Catalog{}, err
	}
	features := resourcev2.FeatureSet{}
	if c.featureMode.Load() == 1 {
		features.Traits = []resourcev2.Feature{resourcev2.FeatureSourceSessions}
	}
	if features, err = c.withStatedDryRun(ctx, catalog, features); err != nil {
		return resourcev2.Catalog{}, err
	}
	if features, err = c.withStatedPatch(ctx, catalog, features); err != nil {
		return resourcev2.Catalog{}, err
	}
	if err = resourcev2.ValidateCatalogFeatures(catalog, features); err != nil {
		return resourcev2.Catalog{}, err
	}
	if token != "" {
		c.catalog.Store(&clientCatalog{route: in.Route, token: token, value: catalog})
		return catalogResult(catalog, sourceType), nil
	}
	return catalog, nil
}

func catalogResult(catalog resourcev2.Catalog, sourceType string) resourcev2.Catalog {
	if sourceType == "" {
		return cloneTransportCatalog(catalog)
	}
	for i := range catalog.Types {
		if catalog.Types[i].Type == sourceType {
			catalog.Types = catalog.Types[i : i+1 : i+1]
			return catalog
		}
	}
	catalog.Types = nil
	return catalog
}

// unsent marks what failed before a request left this host: nothing was written.
func unsent(err error) error { return actionoutcome.MarkRefused(err) }

// finiteClientOperation retains admission before encoding and validates decoded
// results against that same descriptor, never a newly fetched catalog.
func finiteClientOperation[I, P, O any](
	ctx context.Context,
	c *Client,
	in I,
	encode func(I) (P, error),
	wrap func(P) *resourcepb.Request,
	decode func(*resourcepb.Response) (O, error),
) (O, error) {
	var zero O
	descriptor, err := resourcev2.AdmitOperation(ctx, c, in)
	if err != nil {
		return zero, unsent(err)
	}
	p, err := encode(in)
	if err != nil {
		return zero, unsent(err)
	}
	request := wrap(p)
	out, err := c.call(ctx, request)
	if err != nil {
		return zero, err
	}
	value, err := decode(out)
	if err == nil {
		value, err = resourcev2.AdmitOperationResult(ctx, in, value, descriptor)
	}
	if err != nil {
		if isWrite(request) {
			err = actionoutcome.MarkUnknown(err)
		}
		return zero, err
	}
	return value, nil
}

func decodeRecordResponse(out *resourcepb.Response) (resourcev2.Record, error) {
	if out.GetRecord() == nil {
		return resourcev2.Record{}, invalid("unexpected response result")
	}
	return resourcev2.FromProtoRecord(out.GetRecord())
}

func decodePageResponse(out *resourcepb.Response) (resourcev2.SourcePage, error) {
	if out.GetPage() == nil {
		return resourcev2.SourcePage{}, invalid("unexpected response result")
	}
	return resourcev2.FromProtoSourcePage(out.GetPage())
}

func decodeValueResponse(out *resourcepb.Response) (resourcev2.Value, error) {
	if out.GetValue() == nil {
		return resourcev2.Value{}, invalid("unexpected response result")
	}
	return resourcev2.FromProtoValue(out.GetValue())
}

// Get reads an explicit representation and validates its admitted provenance.
func (c *Client) Get(ctx context.Context, in resourcev2.GetRequest) (resourcev2.Record, error) {
	return finiteClientOperation(ctx, c, in, resourcev2.ToProtoGetRequest,
		func(p *resourcepb.GetInput) *resourcepb.Request {
			return &resourcepb.Request{Operation: &resourcepb.Request_Get{Get: p}}
		}, decodeRecordResponse)
}

// Enumerate acquires a bounded source page under the accepted catalog observation.
func (c *Client) Enumerate(ctx context.Context, in resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
	return finiteClientOperation(ctx, c, in, resourcev2.ToProtoEnumerateRequest,
		func(p *resourcepb.EnumerateInput) *resourcepb.Request {
			return &resourcepb.Request{Operation: &resourcepb.Request_Enumerate{Enumerate: p}}
		}, decodePageResponse)
}

// NativeQuery executes the provider's native query contract and validates its page.
func (c *Client) NativeQuery(ctx context.Context, in resourcev2.NativeQueryRequest) (resourcev2.SourcePage, error) {
	return finiteClientOperation(ctx, c, in, resourcev2.ToProtoNativeQueryRequest,
		func(p *resourcepb.NativeQueryInput) *resourcepb.Request {
			return &resourcepb.Request{Operation: &resourcepb.Request_NativeQuery{NativeQuery: p}}
		}, decodePageResponse)
}

var (
	_ resourcev2.DryRunMutator = (*Client)(nil)
	_ resourcev2.PatchMutator  = (*Client)(nil)
)

// Mutate admits the exact requested write verb and validates the returned record. It takes
// no dry run and no patch: a request with DryRun or Patch set is INVALID_REQUEST and nothing
// is sent.
func (c *Client) Mutate(ctx context.Context, in resourcev2.MutationRequest) (resourcev2.Record, error) {
	if in.DryRun {
		return resourcev2.Record{}, unsent(invalid("a dry run goes to MutateDryRun, never to Mutate"))
	}
	if in.Patch != nil {
		return resourcev2.Record{}, unsent(invalid("a patch goes to MutatePatch, never to Mutate"))
	}
	return c.mutate(ctx, in)
}

// MutateDryRun asks for the record an update or create would store, with nothing written.
// The request must have DryRun set. It goes to a plugin only if the plugin states
// FeatureMutationDryRun and the catalog declares Capability.DryRun for the verb and
// scope; otherwise it is answered UNSUPPORTED with nothing sent, since a plugin that does
// not know the field would perform the write. A dry run of a patch needs the plugin to state
// FeatureMutationPatch as well, and a capability that declares both.
func (c *Client) MutateDryRun(ctx context.Context, in resourcev2.MutationRequest) (resourcev2.Record, error) {
	if !in.DryRun {
		return resourcev2.Record{}, invalid("MutateDryRun takes a dry run: DryRun must be set")
	}
	if err := c.checkMutationDryRun(ctx, in); err != nil {
		return resourcev2.Record{}, err
	}
	if in.Patch != nil {
		if err := c.checkMutationPatch(ctx, in); err != nil {
			return resourcev2.Record{}, err
		}
	}
	return c.mutate(ctx, in)
}

// MutatePatch applies a field patch to an update, all or none. The request must have Patch
// set and DryRun clear. It goes to a plugin only if the plugin states FeatureMutationPatch
// and the catalog declares Capability.Patch for the update and scope; otherwise it is
// answered UNSUPPORTED with nothing sent, so a host that cannot patch offers whole-object
// edits only.
func (c *Client) MutatePatch(ctx context.Context, in resourcev2.MutationRequest) (resourcev2.Record, error) {
	if in.Patch == nil {
		return resourcev2.Record{}, unsent(invalid("MutatePatch takes a patch: Patch must be set"))
	}
	if in.DryRun {
		return resourcev2.Record{}, unsent(invalid("a dry run of a patch goes to MutateDryRun, never to MutatePatch"))
	}
	if err := c.checkMutationPatch(ctx, in); err != nil {
		return resourcev2.Record{}, err
	}
	return c.mutate(ctx, in)
}

func (c *Client) mutate(ctx context.Context, in resourcev2.MutationRequest) (resourcev2.Record, error) {
	return finiteClientOperation(ctx, c, in, resourcev2.ToProtoMutationRequest,
		func(p *resourcepb.MutationInput) *resourcepb.Request {
			return &resourcepb.Request{Operation: &resourcepb.Request_Mutate{Mutate: p}}
		}, decodeRecordResponse)
}
