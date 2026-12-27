package plugin //nolint:testpackage // Drive the real server through the unexported registration and the raw wire.

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const (
	delegationOwner = "widgets"
	// delegationSecret is the token of the tests. No error, log or encoding may show it.
	delegationSecret = "tok-0123456789abcdef0123456789ab"

	inactiveSentence = "The delegated action is not active."
	noDelegation     = "The action takes no delegation."
	needsConnection  = "A delegation token needs a connection action."
	noDryRun         = "a dry run carries no delegation token"
	pinnedFinite     = "a delegated action is a pinned finite action"
)

type delegationBind struct {
	plan     bool
	owner    string
	route    resourcev2.AccessRoute
	token    []byte
	done     <-chan struct{}
	deadline bool
}

type boundKey struct{}

// delegationBinder stands in for the process-wide hostconnections binding.
type planKey struct{}

type delegationBinder struct {
	mu    sync.Mutex
	binds []delegationBind
	err   error
}

// PlanContext binds as Context does, and marks what the provider is given.
func (b *delegationBinder) PlanContext(
	ctx context.Context, owner string, route resourcev2.AccessRoute, token []byte,
) (context.Context, error) {
	bound, err := b.Context(ctx, owner, route, token)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.binds[len(b.binds)-1].plan = true
	return context.WithValue(bound, planKey{}, true), nil
}

func (b *delegationBinder) Context(
	ctx context.Context, owner string, route resourcev2.AccessRoute, token []byte,
) (context.Context, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, deadline := ctx.Deadline()
	b.binds = append(b.binds, delegationBind{
		owner: owner, route: route, token: bytes.Clone(token), done: ctx.Done(), deadline: deadline,
	})
	if b.err != nil {
		return nil, b.err
	}
	return context.WithValue(ctx, boundKey{}, true), nil
}

func (b *delegationBinder) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.binds)
}

type delegatedRun struct {
	action   string
	hasToken bool
	bound    bool
	ctx      context.Context
}

type delegationFixture struct {
	t       *testing.T
	client  *Client
	ctx     context.Context
	binder  *delegationBinder
	runs    chan delegatedRun
	handled atomic.Int32
	control *resourcev2.Controller[string]
	// hold, when set, blocks every handler until it is closed.
	hold    chan struct{}
	entered chan struct{}
	own     resourcev2.AccessRoute
}

func newDelegationFixture(t *testing.T, binder *delegationBinder) *delegationFixture {
	t.Helper()
	f := &delegationFixture{
		t: t, binder: binder, runs: make(chan delegatedRun, 16), entered: make(chan struct{}, 16),
		own: testGet().Route,
	}
	handler := func(ctx context.Context, _ *string, request resourcev2.ActionRequest) (resourcev2.Value, error) {
		f.handled.Add(1)
		bound, _ := ctx.Value(boundKey{}).(bool)
		f.runs <- delegatedRun{action: request.Action, hasToken: request.DelegationToken != nil, bound: bound, ctx: ctx}
		f.entered <- struct{}{}
		if f.hold != nil {
			<-f.hold
		}
		return resourcev2.Value{Kind: "string", String: "done:" + request.Action}, nil
	}
	base := &nativeOnlyActionProvider{}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: base.Catalog,
		Registrations: []resourcev2.Registration[string]{{
			Type:    "opaque/type",
			Actions: []sdkaction.Descriptor{{ID: "describe", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead}},
			Action:  handler,
		}},
		ConnectionActions: &resourcev2.ConnectionActionRegistration[string]{
			Actions: []sdkaction.Descriptor{
				{ID: "local", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectRead},
				{
					ID: "borrow", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite,
					ConnectionOwner: delegationOwner,
				},
				{
					ID: "borrow-other", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite,
					ConnectionOwner: delegationOwner,
				},
			},
			Action: handler,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := controller.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	f.control = controller
	var connections ConnectionBinder
	if binder != nil {
		connections = binder
	}
	s := grpc.NewServer()
	register(s, controller, nil, connections)
	f.client = NewClient(pipe(t, s))
	f.ctx = acceptedCatalogContext(context.Background(), t, f.client, f.own)
	if _, err = f.client.Features(f.ctx); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *delegationFixture) descriptor(id string) sdkaction.Descriptor {
	f.t.Helper()
	actions, err := f.client.GetActions(f.ctx, f.own, "")
	if err != nil {
		f.t.Fatal(err)
	}
	for _, d := range actions {
		if d.ID == id {
			return d
		}
	}
	f.t.Fatalf("no connection action %q in %v", id, actions)
	return sdkaction.Descriptor{}
}

func (f *delegationFixture) request(id string, route resourcev2.AccessRoute, token string) resourcev2.ActionRequest {
	d := f.descriptor(id)
	in := resourcev2.ActionRequest{
		Route: route, Action: id, Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
		ExpectedDescriptor: &d,
	}
	if token != "" {
		in.DelegationToken = resourcev2.DelegationToken(token)
	}
	return in
}

// prepared runs an action the way the host does: pinned, and with no discovery.
func (f *delegationFixture) prepared(id string, route resourcev2.AccessRoute, token string) (resourcev2.Value, error) {
	f.t.Helper()
	return f.client.ActionPrepared(f.ctx, f.request(id, route, token), resourcev2.ResourceType{})
}

// raw sends the message as a caller that skips the client's checks would.
func (f *delegationFixture) raw(p *resourcepb.ActionInput) error {
	f.t.Helper()
	ctx, err := outgoingSession(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	e := &envelope{message: &resourcepb.Response{}}
	err = f.client.conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName,
		&resourcepb.Request{Version: contract.ResourceWire, Operation: &resourcepb.Request_Action{Action: p}}, e,
		grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
	if err == nil {
		err = e.err
	}
	return domainErrorOrNil(err)
}

func (f *delegationFixture) rawProto(request resourcev2.ActionRequest) *resourcepb.ActionInput {
	f.t.Helper()
	p, err := resourcev2.ToProtoActionRequest(request)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// requireRefusal checks the fixed code and sentence of a refusal, and that nothing of the token is in it.
func requireRefusal(t *testing.T, err error, code, sentence string) {
	t.Helper()
	var classified *resourcev2.ResourceOperationError
	if !errors.As(err, &classified) {
		t.Fatalf("error = %v, want a classified %s", err, code)
	}
	if classified.Code != code || (sentence != "" && classified.Message != sentence) {
		t.Fatalf("error = %s %q, want %s %q", classified.Code, classified.Message, code, sentence)
	}
	for _, shown := range []string{err.Error(), classified.Message, classified.Title} {
		for _, leak := range []string{delegationSecret, hex.EncodeToString([]byte(delegationSecret)), delegationOwner} {
			if strings.Contains(shown, leak) {
				t.Fatalf("the refusal %q shows %q", shown, leak)
			}
		}
	}
}

func (f *delegationFixture) requireNoRun(wantBinds int) {
	f.t.Helper()
	if got := f.handled.Load(); got != 0 {
		f.t.Fatalf("the provider ran %d times for a refused call", got)
	}
	if f.binder != nil && f.binder.count() != wantBinds {
		f.t.Fatalf("the binding was asked %d times, want %d", f.binder.count(), wantBinds)
	}
}

func TestDelegatedActionRunsUnderItsOwnBindingAndNoOther(t *testing.T) {
	binder := &delegationBinder{}
	f := newDelegationFixture(t, binder)
	borrowed := resourcev2.AccessRoute{Connection: "borrowed"}

	value, err := f.prepared("borrow", borrowed, delegationSecret)
	if err != nil || value.String != "done:borrow" {
		t.Fatalf("delegated action = %+v, %v", value, err)
	}
	run := <-f.runs
	if run.action != "borrow" || run.hasToken || !run.bound {
		t.Fatalf("the provider saw %+v, want a bound context without a token", run)
	}
	if len(binder.binds) != 1 {
		t.Fatalf("the binding was asked %d times for one call", len(binder.binds))
	}
	bind := binder.binds[0]
	// The owner is the descriptor's, the route is the request's, and the token is the request's.
	if bind.owner != delegationOwner || bind.route != borrowed || string(bind.token) != delegationSecret {
		t.Fatal("the binding did not receive the call's owner, route and token")
	}
	select {
	case <-bind.done:
	default:
		t.Fatal("binding survived handler return")
	}

	// Detached contexts keep their values, but not authority to dispatch again.
	_, err = f.control.Action(context.WithoutCancel(run.ctx), f.request("borrow", borrowed, ""))
	requireRefusal(t, err, "DELEGATION_NOT_ACTIVE", inactiveSentence)

	// A call with no delegation gets no token and no binding, and never asks the binding.
	value, err = f.prepared("local", f.own, "")
	if err != nil || value.String != "done:local" {
		t.Fatalf("plain connection action = %+v, %v", value, err)
	}
	run = <-f.runs
	if run.action != "local" || run.hasToken || run.bound {
		t.Fatalf("a plain call saw %+v", run)
	}
	if binder.count() != 1 {
		t.Fatalf("a plain call asked the binding: %d calls", binder.count())
	}
}

func TestDelegationEndsOnCancelWhileHandlerStillRuns(t *testing.T) {
	binder := &delegationBinder{}
	f := newDelegationFixture(t, binder)
	f.hold = make(chan struct{})
	request := f.request("borrow", resourcev2.AccessRoute{Connection: "borrowed"}, delegationSecret)
	request.OperationID = "borrow-1"
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, _ = f.client.ActionPrepared(f.ctx, request, resourcev2.ResourceType{})
	}()
	defer func() { close(f.hold); <-returned }()
	<-f.entered
	found, err := f.client.CancelAction(t.Context(), request.OperationID)
	if err != nil || !found {
		t.Fatalf("cancel: found=%v, err=%v", found, err)
	}
	bind := binder.binds[0]
	if !bind.deadline {
		t.Error("the binding lacks the operation deadline")
	}
	select {
	case <-bind.done:
	default:
		t.Fatal("the binding outlived cancellation")
	}
}

func TestDelegatedActionRefusals(t *testing.T) {
	borrowed := resourcev2.AccessRoute{Connection: "borrowed"}
	type refusal struct {
		name     string
		code     string
		sentence string
		send     func(f *delegationFixture) error
	}
	for _, tc := range []refusal{
		{"absent token, through the client", "DELEGATION_NOT_ACTIVE", inactiveSentence, func(f *delegationFixture) error {
			_, err := f.client.ActionPrepared(f.t.Context(), f.request("borrow", borrowed, ""), resourcev2.ResourceType{})
			return err
		}},
		{"absent token, on the wire", "DELEGATION_NOT_ACTIVE", inactiveSentence, func(f *delegationFixture) error {
			p := f.rawProto(f.request("borrow", borrowed, ""))
			f.ctx = f.t.Context()
			return f.raw(p)
		}},
		{"wrong action: no owner, through the client", "INVALID_REQUEST", noDelegation, func(f *delegationFixture) error {
			_, err := f.prepared("local", borrowed, delegationSecret)
			return err
		}},
		{"wrong action: no owner, on the wire", "INVALID_REQUEST", noDelegation, func(f *delegationFixture) error {
			return f.raw(f.rawProto(f.request("local", borrowed, delegationSecret)))
		}},
		{"missing pin on the wire", "INVALID_REQUEST", pinnedFinite, func(f *delegationFixture) error {
			request := f.request("borrow", borrowed, delegationSecret)
			request.ExpectedDescriptor = nil
			return f.raw(f.rawProto(request))
		}},
		{"wrong action: it does not exist", "RESET_REQUIRED", "", func(f *delegationFixture) error {
			request := f.request("borrow", borrowed, delegationSecret)
			request.Action = "absent"
			return f.raw(f.rawProto(request))
		}},
		{"wrong target: an instance target", "INVALID_REQUEST", needsConnection, func(f *delegationFixture) error {
			p := f.rawProto(f.request("borrow", borrowed, delegationSecret))
			p.Reference = &resourcepb.ResourceReference{Address: &resourcepb.ResourceAddress{
				Provider: "test", Authority: "authority", Type: "opaque/type", Id: "opaque/id",
			}}
			return f.raw(p)
		}},
		{"wrong target: a type target", "INVALID_REQUEST", needsConnection, func(f *delegationFixture) error {
			p := f.rawProto(f.request("borrow", borrowed, delegationSecret))
			p.TypeTarget = &resourcepb.TypeActionTarget{Provider: "test", Authority: "authority", Type: "opaque/type"}
			return f.raw(p)
		}},
		{"wrong target: a plugin action", "INVALID_REQUEST", needsConnection, func(f *delegationFixture) error {
			p := f.rawProto(f.request("borrow", borrowed, delegationSecret))
			p.Route = nil
			return f.raw(p)
		}},
		{"a token of no bytes", "INVALID_REQUEST", "Invalid delegation token.", func(f *delegationFixture) error {
			request := f.request("borrow", borrowed, "")
			request.DelegationToken = resourcev2.DelegationToken{}
			_, err := f.client.ActionPrepared(f.ctx, request, resourcev2.ResourceType{})
			return err
		}},
		{"a token over the bound, on the wire", "INVALID_REQUEST", "", func(f *delegationFixture) error {
			p := f.rawProto(f.request("borrow", borrowed, delegationSecret))
			p.DelegationToken = bytes.Repeat([]byte{'x'}, resourcev2.MaxDelegationTokenBytes+1)
			return f.raw(p)
		}},
		{"a token over the bound, through the client", "INVALID_REQUEST", "", func(f *delegationFixture) error {
			request := f.request("borrow", borrowed, "")
			request.DelegationToken = bytes.Repeat([]byte{'x'}, resourcev2.MaxDelegationTokenBytes+1)
			_, err := f.client.ActionPrepared(f.ctx, request, resourcev2.ResourceType{})
			return err
		}},
		{"prepared dispatch only", "INVALID_REQUEST", pinnedFinite, func(f *delegationFixture) error {
			_, err := f.client.Action(f.ctx, f.request("borrow", borrowed, delegationSecret))
			return err
		}},
		{"a dry run with a token, through the client", "INVALID_REQUEST", noDryRun, func(f *delegationFixture) error {
			_, err := f.client.PreviewAction(f.ctx, f.request("borrow", borrowed, delegationSecret))
			return err
		}},
		{"a dry run with a token, on the wire", "INVALID_REQUEST", noDryRun, func(f *delegationFixture) error {
			p := f.rawProto(f.request("borrow", borrowed, delegationSecret))
			p.DryRun = true
			ctx, err := outgoingSession(metadataWith(f.ctx, thisSDKAnnounces))
			if err != nil {
				f.t.Fatal(err)
			}
			e := &envelope{message: &resourcepb.Response{}}
			err = f.client.conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName,
				&resourcepb.Request{Version: contract.ResourceWire, Operation: &resourcepb.Request_Action{Action: p}}, e,
				grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
			if err == nil {
				err = e.err
			}
			return domainErrorOrNil(err)
		}},
		{"a stream with a token, through the client", "INVALID_REQUEST", "", func(f *delegationFixture) error {
			out := make(chan preparedTestEvent, 4)
			request := f.request("borrow", borrowed, delegationSecret)
			return f.client.StreamActionPrepared(f.ctx, request, resourcev2.ResourceType{}, out)
		}},
		{"a stream with a token, on the wire", "INVALID_REQUEST", "", func(f *delegationFixture) error {
			p := f.rawProto(f.request("borrow", borrowed, delegationSecret))
			ctx, err := outgoingSession(f.ctx)
			if err != nil {
				f.t.Fatal(err)
			}
			stream, err := f.client.conn.NewStream(ctx, &resourcepb.ResourceAncillary_ServiceDesc.Streams[1],
				resourcepb.ResourceAncillary_StreamAction_FullMethodName,
				grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
			if err != nil {
				f.t.Fatal(err)
			}
			if err = stream.SendMsg(&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: p}); err != nil {
				f.t.Fatal(err)
			}
			if err = stream.CloseSend(); err != nil {
				f.t.Fatal(err)
			}
			for err == nil {
				err = stream.RecvMsg(&envelope{message: &resourcepb.ActionStreamEvent{}})
			}
			return domainError(err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDelegationFixture(t, &delegationBinder{})
			err := tc.send(f)
			if err == nil {
				t.Fatal("the call was admitted")
			}
			requireRefusal(t, err, tc.code, tc.sentence)
			f.requireNoRun(0)
		})
	}
}

// A server with no binding, or whose binding refuses, cannot run a delegated action: the provider
// never runs, and the refusal is the one inactive-delegation answer whatever the binding said.
func TestDelegatedActionWithoutALiveBindingIsRefused(t *testing.T) {
	borrowed := resourcev2.AccessRoute{Connection: "borrowed"}
	t.Run("no binding", func(t *testing.T) {
		f := newDelegationFixture(t, nil)
		_, err := f.client.ActionPrepared(f.ctx, f.request("borrow", borrowed, delegationSecret), resourcev2.ResourceType{})
		requireRefusal(t, err, "DELEGATION_NOT_ACTIVE", inactiveSentence)
		f.requireNoRun(0)
	})
	t.Run("the binding refuses", func(t *testing.T) {
		binder := &delegationBinder{err: errors.New("private diagnostic " + delegationSecret)}
		f := newDelegationFixture(t, binder)
		_, err := f.client.ActionPrepared(f.ctx, f.request("borrow", borrowed, delegationSecret), resourcev2.ResourceType{})
		requireRefusal(t, err, "DELEGATION_NOT_ACTIVE", inactiveSentence)
		if strings.Contains(err.Error(), "private diagnostic") {
			t.Fatalf("the binding's own error crossed: %v", err)
		}
		f.requireNoRun(1)
	})
}

// A token is one call's grant. While that call runs, no other call may present it, for the same
// action or another, on the same route or another.
func TestDelegationTokenCannotBeReplayedWhileItsCallRuns(t *testing.T) {
	binder := &delegationBinder{}
	f := newDelegationFixture(t, binder)
	f.hold = make(chan struct{})
	borrowed := resourcev2.AccessRoute{Connection: "borrowed"}
	elsewhere := resourcev2.AccessRoute{Connection: "elsewhere"}

	first := make(chan error, 1)
	go func() {
		_, err := f.client.ActionPrepared(f.ctx, f.request("borrow", borrowed, delegationSecret), resourcev2.ResourceType{})
		first <- err
	}()
	<-f.entered // The first call holds its token inside the provider.

	for name, request := range map[string]resourcev2.ActionRequest{
		"the same action and route":        f.request("borrow", borrowed, delegationSecret),
		"another action":                   f.request("borrow-other", borrowed, delegationSecret),
		"another route":                    f.request("borrow", elsewhere, delegationSecret),
		"another action and another route": f.request("borrow-other", elsewhere, delegationSecret),
	} {
		_, err := f.client.ActionPrepared(f.ctx, request, resourcev2.ResourceType{})
		if err == nil {
			t.Fatalf("%s: a replayed token was admitted", name)
		}
		requireRefusal(t, err, "DELEGATION_NOT_ACTIVE", inactiveSentence)
	}
	if got := f.handled.Load(); got != 1 {
		t.Fatalf("the provider ran %d times, want only the first call", got)
	}
	if binder.count() != 1 {
		t.Fatalf("the binding was asked %d times; a replay must not reach it", binder.count())
	}
	close(f.hold)
	if err := <-first; err != nil {
		t.Fatalf("the first call: %v", err)
	}
}

func TestDelegationRegistryKeepsADigestOfAnInFlightTokenOnly(t *testing.T) {
	var d delegations
	retire, err := d.enter([]byte(delegationSecret))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.enter([]byte(delegationSecret)); err == nil {
		t.Fatal("a second entry of one token was admitted")
	}
	other, err := d.enter([]byte("another token"))
	if err != nil {
		t.Fatalf("a different token was refused: %v", err)
	}
	for key := range d.active {
		if bytes.Contains(key[:], []byte(delegationSecret)) {
			t.Fatal("the registry holds a token's bytes")
		}
	}
	retire()
	other()
	if len(d.active) != 0 {
		t.Fatalf("%d tokens stay registered after their calls ended", len(d.active))
	}
}

func metadataWith(ctx context.Context, announced string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, announced)
}
