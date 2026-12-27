// Package hostconnections provides invocation-scoped access to host-owned connections.
package hostconnections

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
	"google.golang.org/grpc"
)

// ErrHostConnectionsUnavailable rejects calls without a live process binding.
var ErrHostConnectionsUnavailable = errors.New("host connections service is unavailable")

// ResolveTargetRequest selects a host-authorized target through the owner route.
type ResolveTargetRequest struct {
	Route          resourcev2.AccessRoute
	Type           string
	Scope          resourcev2.QueryScope
	Representation string
}

// ResolvedTarget includes the opaque host ID required by finite operations.
type ResolvedTarget struct {
	TargetID string
	Target   resourcev2.ReadTarget
}

// Client exposes owner operations within one delegated tool or connection action.
type Client interface {
	Catalog(context.Context, string, resourcev2.CatalogRequest) (resourcev2.Catalog, error)
	ResolveTarget(context.Context, string, ResolveTargetRequest) (ResolvedTarget, error)
	ResolveSchema(context.Context, string, resourcev2.SchemaRequest) (resourcev2.SchemaBinding, error)
	GetSchemaDocument(context.Context, string, resourcev2.SchemaDocumentRequest) (resourcev2.SchemaDocument, error)
	Get(context.Context, string, string, resourcev2.GetRequest) (resourcev2.Record, error)
	Enumerate(context.Context, string, string, resourcev2.EnumerateRequest) (resourcev2.SourcePage, error)
	Update(context.Context, string, string, resourcev2.MutationRequest) (resourcev2.Record, error)
}

// Service is the host boundary for one consumer process.
// Implementations must authorize each token, owner, route, target, and operation,
// including the current generation and final access check. Schema document
// references identify content; they do not grant access to another schema target.
type Service interface {
	Catalog(context.Context, []byte, string, resourcev2.CatalogRequest) (resourcev2.Catalog, error)
	ResolveTarget(context.Context, []byte, string, ResolveTargetRequest) (ResolvedTarget, error)
	ResolveSchema(context.Context, []byte, string, resourcev2.SchemaRequest) (resourcev2.SchemaBinding, error)
	GetSchemaDocument(context.Context, []byte, string, resourcev2.SchemaDocumentRequest) (resourcev2.SchemaDocument, error)
	Get(context.Context, []byte, string, string, resourcev2.GetRequest) (resourcev2.Record, error)
	Enumerate(context.Context, []byte, string, string, resourcev2.EnumerateRequest) (resourcev2.SourcePage, error)
	Update(context.Context, []byte, string, string, resourcev2.MutationRequest) (resourcev2.Record, error)
}
type contextKey struct{}

// FromContext returns the invocation client, never a global connection.
func FromContext(ctx context.Context) (Client, error) {
	if ctx != nil {
		if c, ok := ctx.Value(contextKey{}).(Client); ok && c != nil {
			return c, nil
		}
	}
	return nil, ErrHostConnectionsUnavailable
}

// Binding owns the callback connection for one plugin process.
// An accepted binding cannot be replaced, even after Close.
type Binding struct {
	mu    sync.Mutex
	conn  *grpc.ClientConn
	bound bool
}

// Bind accepts one callback connection; the caller retains ownership on failure.
func (b *Binding) Bind(conn *grpc.ClientConn) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bound || conn == nil {
		return ErrHostConnectionsUnavailable
	}
	b.conn = conn
	b.bound = true
	return nil
}

// Close retires an accepted connection without permitting its replacement.
func (b *Binding) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil {
		err := b.conn.Close()
		b.conn = nil
		return err
	}
	return nil
}

// Context freezes the invocation owner, route, and copied opaque token.
// A missing binding or selector fails before a consumer handler can run.
func (b *Binding) Context(ctx context.Context, owner string, route resourcev2.AccessRoute, token []byte) (context.Context, error) {
	if b == nil || len(token) == 0 || owner == "" || ctx == nil {
		return nil, ErrHostConnectionsUnavailable
	}
	if _, err := resourcev2.ToProtoAccessRoute(route); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil {
		return nil, ErrHostConnectionsUnavailable
	}
	delegated := &client{
		rpc: pb.NewHostConnectionsClient(b.conn), grant: &tokenHolder{token: bytes.Clone(token)},
		owner: owner, route: route, life: ctx,
	}
	context.AfterFunc(ctx, delegated.retire)
	return context.WithValue(ctx, contextKey{}, delegated), nil
}

// PlanContext is Context for the plan of an action: the connection it carries reads, and refuses every write. The host
// refuses one through the plan's grant too; this tells a planner that writes by mistake at once.
func (b *Binding) PlanContext(
	ctx context.Context, owner string, route resourcev2.AccessRoute, token []byte,
) (context.Context, error) {
	bound, err := b.Context(ctx, owner, route, token)
	if err != nil {
		return nil, err
	}
	delegated, _ := bound.Value(contextKey{}).(*client)
	delegated.plans = true
	return bound, nil
}

// tokenHolder owns only the invocation copy. Each RPC needs independent storage:
// cancellation may erase the grant while gRPC is still serializing a request.
type tokenHolder struct{ token []byte }

func (c *client) snapshot() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.grant == nil {
		return nil
	}
	return bytes.Clone(c.grant.token)
}

func (c *client) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.grant.token)
	c.grant = nil
}

type client struct {
	// plans says that the call is a plan: nothing is written through it.
	plans bool
	mu    sync.Mutex
	grant *tokenHolder
	rpc   pb.HostConnectionsClient
	owner string
	route resourcev2.AccessRoute
	// life is the invocation context. The client dies with it: one a handler keeps past
	// its call, or hands to another goroutine, cannot use the token after the call ends.
	life context.Context
}

const redactedClient = "[borrowed connection]"

func (*client) String() string             { return redactedClient }
func (*client) GoString() string           { return redactedClient }
func (*client) LogValue() slog.Value       { return slog.StringValue(redactedClient) }
func (*client) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redactedClient)) }

func invalid() error {
	return resourcev2.NewError("INVALID_REQUEST", "Invalid host connection request.")
}

// call sends only supported callback variants and admits bounded response frames.
func (c *client) call(ctx context.Context, owner, target string, op any) (*pb.CallResponse, error) {
	if c.life.Err() != nil {
		return nil, resourcev2.DelegationNotActive()
	}
	if owner != c.owner {
		return nil, invalid()
	}
	r := &pb.CallRequest{OwnerPlugin: owner, TargetId: target}
	switch v := op.(type) {
	case *resourcepb.Request:
		r.Operation = &pb.CallRequest_Resource{Resource: v}
	case *pb.ResolveTargetInput:
		r.Operation = &pb.CallRequest_ResolveTarget{ResolveTarget: v}
	case *resourcepb.SchemaRequest:
		r.Operation = &pb.CallRequest_ResolveSchema{ResolveSchema: v}
	case *resourcepb.SchemaDocumentRequest:
		r.Operation = &pb.CallRequest_SchemaDocumentRequest{SchemaDocumentRequest: v}
	default:
		return nil, invalid()
	}
	rpcCtx, cancel := context.WithCancel(rp.AnnounceFeatureExtensions(ctx))
	defer cancel()
	stop := context.AfterFunc(c.life, cancel)
	defer stop()
	r.DelegationToken = c.snapshot()
	if c.life.Err() != nil {
		return nil, resourcev2.DelegationNotActive()
	}
	opt, admission := rp.ResponseAdmission()
	out, err := c.rpc.Call(rpcCtx, r, opt)
	if c.life.Err() != nil {
		return nil, resourcev2.DelegationNotActive()
	}
	if err != nil {
		return nil, rp.ResourceDomainError(err)
	}
	if err = admission(); err != nil {
		return nil, err
	}
	return out, nil
}

// check refuses a route different from the invocation's selected owner connection.
func (c *client) check(route resourcev2.AccessRoute) error {
	if route != c.route {
		return invalid()
	}
	_, err := resourcev2.ToProtoAccessRoute(route)
	return err
}

// Catalog retrieves discovery metadata without granting object read access.
func (c *client) Catalog(ctx context.Context, owner string, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	var z resourcev2.Catalog
	if err := c.check(in.Route); err != nil {
		return z, err
	}
	p, err := resourcev2.ToProtoCatalogRequest(in)
	if err != nil {
		return z, err
	}
	out, err := c.call(ctx, owner, "", &resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: p},
	})
	if err != nil {
		return z, err
	}
	r := out.GetResource()
	if r == nil || r.GetVersion() != contract.ResourceWire || r.GetCatalog() == nil {
		return z, invalid()
	}
	return resourcev2.FromProtoCatalog(r.GetCatalog())
}

// ResolveTarget requires the host response to preserve the requested route and type.
func (c *client) ResolveTarget(ctx context.Context, owner string, in ResolveTargetRequest) (ResolvedTarget, error) {
	var z ResolvedTarget
	if err := c.check(in.Route); err != nil {
		return z, err
	}
	route, err := resourcev2.ToProtoAccessRoute(in.Route)
	if err != nil {
		return z, err
	}
	scope, err := resourcev2.ToProtoQueryScope(in.Scope)
	if err != nil {
		return z, err
	}
	if in.Type == "" || in.Representation == "" {
		return z, invalid()
	}
	out, err := c.call(ctx, owner, "", &pb.ResolveTargetInput{Route: route, Type: in.Type, Scope: scope, Representation: in.Representation})
	if err != nil {
		return z, err
	}
	p := out.GetResolvedTarget()
	if p == nil || p.GetTargetId() == "" {
		return z, invalid()
	}
	t, err := resourcev2.FromProtoReadTarget(p.GetTarget())
	if err != nil {
		return z, err
	}
	if t.Route != c.route || t.Type != in.Type || t.Representation != in.Representation {
		return z, invalid()
	}
	return ResolvedTarget{TargetID: p.GetTargetId(), Target: t}, nil
}

// ResolveSchema resolves only the explicitly selected schema target.
func (c *client) ResolveSchema(ctx context.Context, owner string, in resourcev2.SchemaRequest) (resourcev2.SchemaBinding, error) {
	var z resourcev2.SchemaBinding
	if err := c.check(in.Route); err != nil {
		return z, err
	}
	p, err := resourcev2.ToProtoSchemaRequest(in)
	if err != nil {
		return z, err
	}
	out, err := c.call(ctx, owner, "", p)
	if err != nil {
		return z, err
	}
	if out.GetSchemaBinding() == nil {
		return z, invalid()
	}
	return resourcev2.FromProtoSchemaBinding(out.GetSchemaBinding())
}

// GetSchemaDocument retrieves the exact document for an independently authorized target.
func (c *client) GetSchemaDocument(ctx context.Context, owner string, in resourcev2.SchemaDocumentRequest) (resourcev2.SchemaDocument, error) {
	var z resourcev2.SchemaDocument
	if err := c.check(in.Request.Route); err != nil {
		return z, err
	}
	p, err := resourcev2.ToProtoSchemaDocumentRequest(in)
	if err != nil {
		return z, err
	}
	out, err := c.call(ctx, owner, "", p)
	if err != nil {
		return z, err
	}
	if out.GetSchemaDocument() == nil {
		return z, invalid()
	}
	d, err := resourcev2.FromProtoSchemaDocument(out.GetSchemaDocument())
	if err != nil {
		return z, err
	}
	if d.Reference != in.Reference {
		return z, invalid()
	}
	return d, nil
}

// sameReference ignores scope order and checks incarnation only when requested.
func sameReference(got, requested resourcev2.ResourceReference) bool {
	address, expected := got.Address, requested.Address
	if address.Provider != expected.Provider || address.Authority != expected.Authority ||
		address.Type != expected.Type || address.ID != expected.ID || len(address.Scope) != len(expected.Scope) {
		return false
	}
	for _, entry := range address.Scope {
		if !slices.Contains(expected.Scope, entry) {
			return false
		}
	}
	return requested.Incarnation == nil ||
		(got.Incarnation != nil && *got.Incarnation == *requested.Incarnation)
}

// Get rejects a record that names another resource or requested incarnation.
func (c *client) Get(ctx context.Context, owner, target string, in resourcev2.GetRequest) (resourcev2.Record, error) {
	var z resourcev2.Record
	if target == "" {
		return z, invalid()
	}
	if err := c.check(in.Route); err != nil {
		return z, err
	}
	p, err := resourcev2.ToProtoGetRequest(in)
	if err != nil {
		return z, err
	}
	out, err := c.call(ctx, owner, target, &resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_Get{Get: p},
	})
	if err != nil {
		return z, err
	}
	r := out.GetResource()
	if r == nil || r.GetVersion() != contract.ResourceWire || r.GetRecord() == nil {
		return z, invalid()
	}
	record, err := resourcev2.FromProtoRecord(r.GetRecord())
	if err != nil {
		return z, err
	}
	if !sameReference(record.Reference, in.Reference) {
		return z, invalid()
	}
	return record, nil
}

// Enumerate preserves the owner's finite page, cursor, and coverage metadata.
func (c *client) Enumerate(ctx context.Context, owner, target string, in resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
	var z resourcev2.SourcePage
	if target == "" {
		return z, invalid()
	}
	if err := c.check(in.Target.Route); err != nil {
		return z, err
	}
	p, err := resourcev2.ToProtoEnumerateRequest(in)
	if err != nil {
		return z, err
	}
	out, err := c.call(ctx, owner, target, &resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_Enumerate{Enumerate: p},
	})
	if err != nil {
		return z, err
	}
	r := out.GetResource()
	if r == nil || r.GetVersion() != contract.ResourceWire || r.GetPage() == nil {
		return z, invalid()
	}
	return resourcev2.FromProtoSourcePage(r.GetPage())
}

// Update requires optimistic concurrency and preserves the requested resource identity. It has no
// dry run and no patch: an owner plugin on an SDK from before the field would perform the write, or
// write nothing of what the patch says.
func (c *client) Update(ctx context.Context, owner, target string, in resourcev2.MutationRequest) (resourcev2.Record, error) {
	var z resourcev2.Record
	if target == "" || in.Operation != "update" || in.DryRun || in.Patch != nil ||
		in.ExpectedRevision == nil || *in.ExpectedRevision == "" {
		return z, invalid()
	}
	if c.plans {
		return z, resourcev2.WriteRefused(resourcev2.NewError("UNSUPPORTED", "A plan reads: the host writes what it says."))
	}
	if err := c.check(in.Route); err != nil {
		return z, err
	}
	p, err := resourcev2.ToProtoMutationRequest(in)
	if err != nil {
		return z, err
	}
	out, err := c.call(ctx, owner, target, &resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_Mutate{Mutate: p},
	})
	if err != nil {
		return z, err
	}
	r := out.GetResource()
	if r == nil || r.GetVersion() != contract.ResourceWire || r.GetRecord() == nil {
		return z, invalid()
	}
	record, err := resourcev2.FromProtoRecord(r.GetRecord())
	if err != nil {
		return z, err
	}
	if !sameReference(record.Reference, in.Reference) {
		return z, invalid()
	}
	return record, nil
}
