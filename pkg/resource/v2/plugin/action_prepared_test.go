package plugin

import (
	"context"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

type preparedTestEvent = sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]

type preparedCalls struct{ unary, finite, streams, features int32 }
type preparedRPCs struct{ unary, finite, streams, features atomic.Int32 }

func (p *preparedRPCs) server(interceptors ...grpc.UnaryServerInterceptor) *grpc.Server {
	countUnary := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		p.unary.Add(1)
		if in, ok := req.(*resourcepb.Request); ok {
			if in.GetFeatures() != nil {
				p.features.Add(1)
			}
			if in.GetAction() != nil {
				p.finite.Add(1)
			}
		}
		return next(ctx, req)
	}
	return grpc.NewServer(
		grpc.ChainUnaryInterceptor(append([]grpc.UnaryServerInterceptor{countUnary}, interceptors...)...),
		grpc.StreamInterceptor(func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			p.streams.Add(1)
			return next(srv, stream)
		}),
	)
}

func (p *preparedRPCs) assertCalls(t *testing.T, want preparedCalls) {
	t.Helper()
	got := preparedCalls{unary: p.unary.Swap(0), finite: p.finite.Swap(0), streams: p.streams.Swap(0), features: p.features.Swap(0)}
	if got != want {
		t.Fatalf("gRPC counts = %+v, want %+v", got, want)
	}
}

func onePreparedCall(streaming bool) preparedCalls {
	if streaming {
		return preparedCalls{streams: 1}
	}
	return preparedCalls{unary: 1, finite: 1}
}

type preparedActionProvider struct {
	streamProvider

	descriptor        sdkaction.Descriptor
	started           chan struct{}
	retireOnExecution bool
	executions        atomic.Int32
	stale             atomic.Bool
	changed           atomic.Bool
	disallowed        atomic.Bool
}

func (p *preparedActionProvider) Catalog(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	catalog, err := p.streamProvider.Catalog(ctx, in)
	if p.stale.Load() {
		catalog.Revision += "-new"
	}
	if p.disallowed.Load() {
		catalog.Types[0].Capabilities = nil
	}
	return catalog, err
}

func (p *preparedActionProvider) GetActions(context.Context, resourcev2.AccessRoute, string) ([]sdkaction.Descriptor, error) {
	d := p.descriptor
	if p.changed.Load() {
		d.Effect = sdkaction.EffectWrite
	}
	return []sdkaction.Descriptor{d}, nil
}

const preparedRevisionValue = "9007199254740993"

func preparedValue() resourcev2.Value {
	return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
		"revision": {Kind: "int64", Int: preparedRevisionValue},
	}}
}

func (p *preparedActionProvider) recordExecution() {
	p.executions.Add(1)
	if p.retireOnExecution {
		p.stale.Store(true)
	}
}

func (p *preparedActionProvider) Action(ctx context.Context, _ resourcev2.ActionRequest) (resourcev2.Value, error) {
	p.recordExecution()
	if p.started != nil {
		close(p.started)
		<-ctx.Done()
		return resourcev2.Value{}, ctx.Err()
	}
	return preparedValue(), nil
}

func (p *preparedActionProvider) StreamAction(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
	p.recordExecution()
	if err := emit(ctx, out, readyEvent()); err != nil {
		return err
	}
	if p.started != nil {
		close(p.started)
		<-ctx.Done()
		return ctx.Err()
	}
	data := preparedValue()
	return emitAll(ctx, out, preparedTestEvent{Type: sdkaction.EventProgress, Data: &data}, preparedTestEvent{Type: sdkaction.EventComplete, Data: &data})
}

func preparedDescriptor(scope sdkaction.Scope, streaming bool) sdkaction.Descriptor {
	schema := sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{"revision": {Type: sdkaction.SchemaInteger}},
		Required:   []string{"revision"},
	}
	d := sdkaction.Descriptor{
		ID: "observe", Scope: scope, Effect: sdkaction.EffectRead, Streaming: streaming,
		Cancellation: sdkaction.CancellationStop, ParamsSchema: &schema, OutputSchema: &schema,
	}
	if streaming {
		d.ProgressSchema = &schema
	}
	return d
}

func preparedRequest(d sdkaction.Descriptor) (in resourcev2.ActionRequest, key string) {
	r := testGet()
	in = resourcev2.ActionRequest{Action: d.ID, Input: preparedValue()}
	switch d.Scope {
	case sdkaction.ScopeInstance:
		in.Route, in.Reference, key = r.Route, r.Reference, r.Reference.Address.Type
	case sdkaction.ScopeType:
		a := r.Reference.Address
		in.Route, key = r.Route, a.Type
		in.TypeTarget = &resourcev2.TypeActionTarget{Provider: a.Provider, Authority: a.Authority, Type: key}
	case sdkaction.ScopeConnection:
		in.Route = r.Route
	}
	return in, key
}

func discoverPreparedAction(
	t testing.TB, ctx context.Context, c *Client, d sdkaction.Descriptor,
) (context.Context, resourcev2.ActionRequest, resourcev2.ResourceType) {
	t.Helper()
	in, key := preparedRequest(d)
	var typ resourcev2.ResourceType
	if in.Route.Connection != "" {
		catalog, err := c.Catalog(ctx, resourcev2.CatalogRequest{Route: in.Route})
		if err != nil {
			t.Fatal(err)
		}
		if key == "" {
			ctx = resourcev2.WithCatalogRevision(ctx, catalog.Revision)
		} else {
			ctx = resourcev2.WithCatalogRevisionForRoute(ctx, catalog.Provider, in.Route, catalog.Revision)
			typ = catalog.Types[0]
		}
	}
	actions, err := c.GetActions(ctx, in.Route, key)
	if err != nil || len(actions) != 1 {
		t.Fatalf("discover %s action: %v, %v", d.Scope, actions, err)
	}
	in.ExpectedDescriptor = &actions[0]
	if _, err := c.Features(ctx); err != nil {
		t.Fatal(err)
	}
	in.OperationID = "prepared-test-run"
	return ctx, in, typ
}

type preparedResult struct {
	value  resourcev2.Value
	events []preparedTestEvent
	err    error
}

func runPreparedAction(
	ctx context.Context, c *Client, in resourcev2.ActionRequest, typ resourcev2.ResourceType, streaming bool,
) preparedResult {
	if !streaming {
		value, err := c.ActionPrepared(ctx, in, typ)
		return preparedResult{value: value, err: err}
	}
	out := make(chan preparedTestEvent, 4)
	err := c.StreamActionPrepared(ctx, in, typ, out)
	var events []preparedTestEvent
	for len(out) > 0 {
		events = append(events, <-out)
	}
	return preparedResult{events: events, err: err}
}

func BenchmarkActionProgressRPC(b *testing.B) {
	const updates = 100
	script := make([]preparedTestEvent, 0, updates+2)
	script = append(script, readyEvent())
	for i := range updates {
		script = append(script, progressEvent(strconv.Itoa(i)))
	}
	script = append(script, completeEvent("finished"))

	for _, tc := range []struct {
		name  string
		pause time.Duration
	}{
		{name: "normal"},
		{name: "slow", pause: 100 * time.Microsecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			descriptor := scriptedStreaming()
			descriptor.Effect = sdkaction.EffectWrite
			var executions atomic.Int64
			c := scriptedPair(b, &scriptedActions{
				descriptors: []sdkaction.Descriptor{descriptor},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
					executions.Add(1)
					return emitAll(ctx, out, script...)
				},
			})
			ctx, in, typ := discoverPreparedAction(b, b.Context(), c, descriptor)
			in.OperationID = "" // This benchmark measures delivery, not operation registry churn.

			b.ReportAllocs()
			for b.Loop() {
				callCtx, cancel := context.WithTimeout(ctx, scopeWatchGuard)
				out := make(chan preparedTestEvent)
				var streamErr error
				go func() {
					streamErr = c.StreamActionPrepared(callCtx, in, typ, out)
					close(out)
				}()
				n := 0
				for event := range out {
					if n >= len(script) {
						cancel()
						b.Fatalf("unexpected extra event: %s", event.Type)
					}
					want := script[n]
					if event.Type != want.Type || (want.Data != nil &&
						(event.Data == nil || event.Data.Kind != want.Data.Kind || event.Data.String != want.Data.String)) {
						cancel()
						b.Fatalf("event %d = %s %+v, want %s %+v", n, event.Type, event.Data, want.Type, want.Data)
					}
					if tc.pause != 0 && event.Type == sdkaction.EventProgress && n%10 == 0 {
						// Keep the caller channel unread while the next frame arrives.
						time.Sleep(tc.pause)
					}
					n++
				}
				cancel()
				if streamErr != nil || n != len(script) {
					b.Fatalf("stream delivered %d of %d events: %v", n, len(script), streamErr)
				}
			}
			if got := executions.Load(); got != int64(b.N) {
				b.Fatalf("native action executed %d times, want %d", got, b.N)
			}
			b.ReportMetric(updates, "updates/op")
		})
	}
}

func testPreparedLanes(t *testing.T, test func(*testing.T, bool)) {
	t.Helper()
	t.Run("unary", func(t *testing.T) { test(t, false) })
	t.Run("stream", func(t *testing.T) { test(t, true) })
}

func TestPreparedActionsUseOneRPCAndRetainServerFences(t *testing.T) {
	testPreparedLanes(t, func(t *testing.T, streaming bool) {
		for _, scope := range []sdkaction.Scope{sdkaction.ScopeInstance, sdkaction.ScopeType, sdkaction.ScopeConnection, sdkaction.ScopePlugin} {
			t.Run(string(scope), func(t *testing.T) {
				p := &preparedActionProvider{descriptor: preparedDescriptor(scope, streaming)}
				var calls preparedRPCs
				s := calls.server()
				RegisterServer(s, p)
				c := NewClient(pipe(t, s))
				base, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
				defer cancel()
				ctx, in, typ := discoverPreparedAction(t, base, c, p.descriptor)
				discovery := preparedCalls{unary: 2, features: 1}
				if scope != sdkaction.ScopePlugin {
					discovery.unary++ // Resource catalog is observed only for routed scopes.
				}
				calls.assertCalls(t, discovery)

				result := runPreparedAction(ctx, c, in, typ, streaming)
				if result.err != nil {
					t.Fatal(result.err)
				}
				if streaming {
					want := []sdkaction.EventType{sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventComplete}
					if got := eventTypes(result.events); !slices.Equal(got, want) {
						t.Fatalf("stream events = %v, want %v", got, want)
					}
					if result.events[2].Data == nil {
						t.Fatal("stream discarded the declared output")
					}
					result.value = *result.events[2].Data
				}
				if got := result.value.Map["revision"]; got.Kind != "int64" || got.Int != preparedRevisionValue {
					t.Fatalf("decoded result changed kind or value: %+v", got)
				}
				calls.assertCalls(t, onePreparedCall(streaming))

				if scope == sdkaction.ScopeConnection || scope == sdkaction.ScopePlugin {
					stray := resourcev2.ResourceType{DefaultRepresentation: "undeclared"}
					got := runPreparedAction(ctx, c, in, stray, streaming)
					if resourcev2.ErrorCode(got.err) != "INVALID_REQUEST" {
						t.Fatalf("nonzero type evidence for %s action: %v", scope, got.err)
					}
					calls.assertCalls(t, preparedCalls{})
				}

				assertServerRefused := func(reason, code string) {
					t.Helper()
					result := runPreparedAction(ctx, c, in, typ, streaming)
					if resourcev2.ErrorCode(result.err) != code || len(result.events) != 0 || actionoutcome.IsUnknown(result.err) {
						t.Fatalf("%s: got %v, events %v; want %s before readiness", reason, result.err, eventTypes(result.events), code)
					}
					calls.assertCalls(t, onePreparedCall(streaming))
					if got := p.executions.Load(); got != 1 {
						t.Fatalf("%s: provider executed %d times, want only the initial run", reason, got)
					}
				}
				if scope != sdkaction.ScopePlugin {
					p.stale.Store(true)
					assertServerRefused("stale catalog revision", "RESET_REQUIRED")
					p.stale.Store(false)
				}
				if scope == sdkaction.ScopeInstance || scope == sdkaction.ScopeType {
					p.disallowed.Store(true)
					assertServerRefused("live type does not admit the cached action capability", "UNSUPPORTED")
					p.disallowed.Store(false)
				}
				p.changed.Store(true)
				assertServerRefused("changed descriptor at the same revision", "RESET_REQUIRED")
			})
		}
	})
}

func TestPreparedActionsRefuseInvalidInputsWithoutRPC(t *testing.T) {
	testPreparedLanes(t, func(t *testing.T, streaming bool) {
		p := &preparedActionProvider{descriptor: preparedDescriptor(sdkaction.ScopeInstance, streaming)}
		var calls preparedRPCs
		s := calls.server()
		RegisterServer(s, p)
		c := NewClient(pipe(t, s))
		base, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
		defer cancel()
		ctx, in, typ := discoverPreparedAction(t, base, c, p.descriptor)
		calls.assertCalls(t, preparedCalls{unary: 3, features: 1})
		assertRefused := func(t *testing.T, ctx context.Context, c *Client, in resourcev2.ActionRequest, typ resourcev2.ResourceType, want string) {
			t.Helper()
			result := runPreparedAction(ctx, c, in, typ, streaming)
			if got := resourcev2.ErrorCode(result.err); got != want || len(result.events) != 0 {
				t.Fatalf("prepared dispatch: got %v, events %v; want %s and no events", result.err, eventTypes(result.events), want)
			}
			calls.assertCalls(t, preparedCalls{})
		}
		for _, tc := range []struct {
			name, code string
			edit       func(*resourcev2.ActionRequest, *resourcev2.ResourceType)
		}{
			{"missing descriptor", "INVALID_REQUEST", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) { in.ExpectedDescriptor = nil }},
			{"invalid descriptor", "INVALID_REQUEST", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) { in.ExpectedDescriptor.Effect = "" }},
			{"wrong descriptor ID", "INVALID_REQUEST", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) { in.ExpectedDescriptor.ID = "other" }},
			{"wrong descriptor scope", "INVALID_REQUEST", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) {
				in.ExpectedDescriptor.Scope = sdkaction.ScopeType
			}},
			{"wrong descriptor lane", "UNSUPPORTED", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) {
				in.ExpectedDescriptor.ProgressSchema = nil
				in.ExpectedDescriptor.Streaming = !streaming
			}},
			{"invalid input", "INVALID_REQUEST", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) {
				in.Input = resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}}
			}},
			{"wrong type", "UNSUPPORTED", func(_ *resourcev2.ActionRequest, typ *resourcev2.ResourceType) { typ.Type = "other" }},
			{"invalid type", "INVALID_REQUEST", func(_ *resourcev2.ActionRequest, typ *resourcev2.ResourceType) {
				typ.DefaultRepresentation = "undeclared"
			}},
			{"unsupported action type", "UNSUPPORTED", func(_ *resourcev2.ActionRequest, typ *resourcev2.ResourceType) { typ.Capabilities = nil }},
			{"invalid target identity", "INVALID_REQUEST", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) {
				in.Reference.Address.Scope = []resourcev2.ScopeEntry{{Dimension: "undeclared", Value: "test"}}
			}},
			{"invalid operation ID", "INVALID_REQUEST", func(in *resourcev2.ActionRequest, _ *resourcev2.ResourceType) { in.OperationID = "invalid/id" }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				request, observed := in, typ
				pin := *in.ExpectedDescriptor
				request.ExpectedDescriptor = &pin
				tc.edit(&request, &observed)
				assertRefused(t, ctx, c, request, observed, tc.code)
			})
		}
		assertRefused(t, base, c, in, typ, "RESET_REQUIRED")
		assertRefused(t, resourcev2.WithCatalogRevision(base, "\xff"), c, in, typ, "RESET_REQUIRED")
		assertRefused(t, ctx, NewClient(c.conn), in, typ, "UNSUPPORTED")
		cancelled, stop := context.WithCancel(ctx)
		stop()
		assertRefused(t, cancelled, c, in, typ, "CANCELLED")
		if got := p.executions.Load(); got != 0 {
			t.Fatalf("%d invalid actions executed", got)
		}
	})
}

func TestColdPluginActionsWithoutOperationIDDoNotNegotiateFeatures(t *testing.T) {
	testPreparedLanes(t, func(t *testing.T, streaming bool) {
		p := &preparedActionProvider{descriptor: preparedDescriptor(sdkaction.ScopePlugin, streaming)}
		var calls preparedRPCs
		s := calls.server()
		RegisterServer(s, p)
		c := NewClient(pipe(t, s))
		in, _ := preparedRequest(p.descriptor)
		in.ExpectedDescriptor = &p.descriptor
		ctx, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
		defer cancel()
		var err error
		if streaming {
			err = c.StreamAction(ctx, in, make(chan preparedTestEvent, 4))
		} else {
			_, err = c.Action(ctx, in)
		}
		if got := calls.features.Load(); err != nil || got != 0 || p.executions.Load() != 1 {
			t.Fatalf("cold plugin action: features calls = %d, executions = %d, err = %v", got, p.executions.Load(), err)
		}
	})
}

func TestPreparedActionsCanBeCancelledByOperationID(t *testing.T) {
	testPreparedLanes(t, func(t *testing.T, streaming bool) {
		p := &preparedActionProvider{
			descriptor: preparedDescriptor(sdkaction.ScopePlugin, streaming),
			started:    make(chan struct{}),
		}
		var calls preparedRPCs
		s := calls.server()
		RegisterServer(s, p)
		c := NewClient(pipe(t, s))
		base, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
		defer cancel()
		ctx, in, typ := discoverPreparedAction(t, base, c, p.descriptor)
		calls.assertCalls(t, preparedCalls{unary: 2, features: 1})
		done := make(chan preparedResult, 1)
		go func() { done <- runPreparedAction(ctx, c, in, typ, streaming) }()
		select {
		case <-p.started:
		case <-ctx.Done():
			t.Fatalf("action did not start: %v", ctx.Err())
		}
		if found, err := c.CancelAction(ctx, in.OperationID); err != nil || !found {
			t.Fatalf("CancelAction found=%v, err=%v", found, err)
		}
		select {
		case result := <-done:
			if streaming {
				want := []sdkaction.EventType{sdkaction.EventReady, sdkaction.EventCancelled}
				if got := eventTypes(result.events); result.err != nil || !slices.Equal(got, want) {
					t.Fatalf("cancelled stream: events = %v, err = %v; want %v", got, result.err, want)
				}
			} else if resourcev2.ErrorCode(result.err) != "CANCELLED" {
				t.Fatalf("cancelled unary call: %v", result.err)
			}
		case <-ctx.Done():
			t.Fatalf("cancelled action did not finish: %v", ctx.Err())
		}
		want := onePreparedCall(streaming)
		want.unary++ // CancelAction is separate from dispatch.
		calls.assertCalls(t, want)
	})
}

// These peers bypass server admission. The prepared client must still check
// results and readiness against the pinned declaration.
type uncheckedPreparedUnaryServer struct {
	resourcepb.UnimplementedResourceProviderServer
	value *resourcepb.Value
}

func (s *uncheckedPreparedUnaryServer) Call(_ context.Context, in *resourcepb.Request) (*resourcepb.Response, error) {
	if in.GetFeatures() != nil {
		return &resourcepb.Response{
			Version: contract.ResourceWire,
			Result: &resourcepb.Response_Features{Features: &resourcepb.FeatureSet{
				Traits: []string{string(resourcev2.FeaturePreparedActions)},
			}},
		}, nil
	}
	if in.GetAction() == nil {
		return nil, status.Error(codes.Unimplemented, "unexpected discovery")
	}
	return &resourcepb.Response{
		Version: contract.ResourceWire, Result: &resourcepb.Response_Value{Value: s.value},
	}, nil
}

func TestPreparedActionsValidateUntrustedResults(t *testing.T) {
	badData, err := resourcev2.ToProtoValue(resourcev2.Value{Kind: "string", String: "not an object"})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("unary output schema", func(t *testing.T) {
		var calls preparedRPCs
		s := calls.server()
		resourcepb.RegisterResourceProviderServer(s, &uncheckedPreparedUnaryServer{value: badData})
		c := NewClient(pipe(t, s))
		d := preparedDescriptor(sdkaction.ScopePlugin, false)
		in, _ := preparedRequest(d)
		in.ExpectedDescriptor = &d
		ctx, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
		defer cancel()
		if _, err := c.Features(ctx); err != nil {
			t.Fatal(err)
		}
		calls.assertCalls(t, preparedCalls{unary: 1, features: 1})
		out, err := c.ActionPrepared(ctx, in, resourcev2.ResourceType{})
		if resourcev2.ErrorCode(err) != "INVALID_REQUEST" || out.Kind != "" || !actionoutcome.IsUnknown(err) {
			t.Fatalf("unary output = %+v, err = %v; want rejected output", out, err)
		}
		calls.assertCalls(t, onePreparedCall(false))
	})

	ready := wireEvent(string(sdkaction.EventReady))
	progress := wireEvent(string(sdkaction.EventProgress))
	progress.Data = badData
	complete := wireEvent(string(sdkaction.EventComplete))
	complete.Data = badData
	for _, tc := range []struct {
		name string
		sent []*resourcepb.ActionStreamEvent
		want []sdkaction.EventType
		code string
	}{
		{"no readiness", nil, nil, "INVALID_REQUEST"},
		{"duplicate readiness", []*resourcepb.ActionStreamEvent{ready, ready}, []sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST"},
		{"invalid progress", []*resourcepb.ActionStreamEvent{ready, progress}, []sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST"},
		{"invalid completion", []*resourcepb.ActionStreamEvent{ready, complete}, []sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST"},
		{"lost terminal", []*resourcepb.ActionStreamEvent{ready}, []sdkaction.EventType{sdkaction.EventReady}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls preparedRPCs
			s := calls.server()
			resourcepb.RegisterResourceProviderServer(s, &uncheckedPreparedUnaryServer{})
			resourcepb.RegisterResourceAncillaryServer(s, &wireActionServer{events: tc.sent})
			c := NewClient(pipe(t, s))
			d := preparedDescriptor(sdkaction.ScopePlugin, true)
			in, _ := preparedRequest(d)
			in.ExpectedDescriptor = &d
			ctx, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
			defer cancel()
			if _, err := c.Features(ctx); err != nil {
				t.Fatal(err)
			}
			calls.assertCalls(t, preparedCalls{unary: 1, features: 1})
			result := runPreparedAction(ctx, c, in, resourcev2.ResourceType{}, true)
			if got := eventTypes(result.events); resourcev2.ErrorCode(result.err) != tc.code || !slices.Equal(got, tc.want) ||
				actionoutcome.IsUnknown(result.err) != (tc.code != "") {
				t.Fatalf("stream events = %v, err = %v; want %v, %q", got, result.err, tc.want, tc.code)
			}
			calls.assertCalls(t, onePreparedCall(true))
		})
	}
}
