package plugin

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A wait that an event ends is bounded only so that a broken watch fails the
// test instead of hanging the run; no assertion depends on how long it took.
const scopeWatchGuard = 10 * time.Second

func awaitEvent[T any](t *testing.T, events <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-events:
		return v
	case <-time.After(scopeWatchGuard):
		t.Fatalf("no %s", what)
	}
	var zero T
	return zero
}

type scopeWatchOpen struct {
	route     resourcev2.AccessRoute
	dimension string
	changed   func()
}

// scopeWatchProvider watches under the test's control: an opened watch hands its
// changed callback to the test, then waits for the end of its context or for end.
type scopeWatchProvider struct {
	qualifiedProvider

	opened chan scopeWatchOpen
	joined chan struct{}
	end    chan struct{}
	result error
	starts atomic.Int32
}

func newScopeWatchProvider() *scopeWatchProvider {
	return &scopeWatchProvider{opened: make(chan scopeWatchOpen, 1), end: make(chan struct{})}
}

func (*scopeWatchProvider) ScopeValues(context.Context, resourcev2.AccessRoute, string) ([]string, error) {
	return []string{"north", "south"}, nil
}

func (p *scopeWatchProvider) WatchScopeValues(
	ctx context.Context,
	route resourcev2.AccessRoute,
	dimension string,
	changed func(),
) error {
	p.starts.Add(1)
	if p.joined != nil {
		defer close(p.joined)
	}
	p.opened <- scopeWatchOpen{route: route, dimension: dimension, changed: changed}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.end:
		return p.result
	}
}

// scopeWatchDeclaredOff implements the watch and declares its traits without it.
type scopeWatchDeclaredOff struct{ scopeWatchProvider }

func (*scopeWatchDeclaredOff) Features(context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureScopeValues}}, nil
}

// scopeWatchHooks observes the server side of watch streams: the first frame of
// a stream can be held at the transport, and the result of every watch handler
// is reported.
type scopeWatchHooks struct {
	gate     chan struct{}
	entered  chan struct{}
	returned chan error
	enter    sync.Once
	let      sync.Once
}

func newScopeWatchHooks() *scopeWatchHooks {
	return &scopeWatchHooks{entered: make(chan struct{}), returned: make(chan error, 8)}
}

// hold stops the first frame of a stream at the transport until release.
func (h *scopeWatchHooks) hold(t *testing.T) {
	t.Helper()
	h.gate = make(chan struct{})
	t.Cleanup(h.release)
}

func (h *scopeWatchHooks) release() { h.let.Do(func() { close(h.gate) }) }

func (h *scopeWatchHooks) intercept(
	srv any,
	ss grpc.ServerStream,
	info *grpc.StreamServerInfo,
	next grpc.StreamHandler,
) error {
	if info.FullMethod != "/omniview.resource.v2.ResourceAncillary/WatchScopeValues" {
		return next(srv, ss)
	}
	err := next(srv, &scopeWatchStream{ServerStream: ss, hooks: h})
	h.returned <- err
	return err
}

type scopeWatchStream struct {
	grpc.ServerStream

	hooks *scopeWatchHooks
}

func (s *scopeWatchStream) SendMsg(m any) error {
	s.hooks.enter.Do(func() { close(s.hooks.entered) })
	if s.hooks.gate != nil {
		<-s.hooks.gate
	}
	return s.ServerStream.SendMsg(m)
}

func scopeWatchPair(
	t *testing.T,
	p resourcev2.Provider,
	hooks *scopeWatchHooks,
) (*Client, resourcev2.AccessRoute) {
	t.Helper()
	s := grpc.NewServer(grpc.ChainStreamInterceptor(hooks.intercept))
	RegisterServer(s, p)
	return NewClient(pipe(t, s)), resourcev2.AccessRoute{Connection: "explicit"}
}

type scopeWatchRun struct {
	signals chan struct{}
	done    chan error
	cancel  context.CancelFunc
}

func startScopeWatch(t *testing.T, c *Client, route resourcev2.AccessRoute, dimension string) *scopeWatchRun {
	t.Helper()
	ctx, cancel := context.WithCancel(acceptedCatalogContext(context.Background(), t, c, route))
	t.Cleanup(cancel)
	run := &scopeWatchRun{signals: make(chan struct{}, 4096), done: make(chan error, 1), cancel: cancel}
	go func() {
		run.done <- c.WatchScopeValues(ctx, route, dimension, func() { run.signals <- struct{}{} })
	}()
	return run
}

func (r *scopeWatchRun) wait(t *testing.T) error {
	t.Helper()
	return awaitEvent(t, r.done, "end of the watch")
}

func TestScopeValuesWatchDeliversEachChangeToTheHost(t *testing.T) {
	p := newScopeWatchProvider()
	c, route := scopeWatchPair(t, p, newScopeWatchHooks())
	run := startScopeWatch(t, c, route, "zones")
	open := awaitEvent(t, p.opened, "open watch")
	if open.route != route || open.dimension != "zones" {
		t.Fatalf("provider watched %+v of %q, want %+v of %q", open.route, open.dimension, route, "zones")
	}
	for range 3 {
		open.changed()
		awaitEvent(t, run.signals, "signal for a change")
	}
	run.cancel()
	if err := run.wait(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("watch ended with %v (class %s), want its caller's cancellation", err, resourcev2.ErrorCode(err))
	}
}

func TestScopeValuesWatchBurstReachesTheHostAsOneMoreSignal(t *testing.T) {
	p := newScopeWatchProvider()
	hooks := newScopeWatchHooks()
	hooks.hold(t)
	c, route := scopeWatchPair(t, p, hooks)
	run := startScopeWatch(t, c, route, "zones")
	open := awaitEvent(t, p.opened, "open watch")
	// The first signal is taken by the server and stopped at the transport: the
	// host is "slow", and everything that follows has to wait behind it.
	open.changed()
	awaitEvent(t, hooks.entered, "first frame at the transport")
	burst := make(chan struct{})
	go func() {
		defer close(burst)
		for range 1000 {
			open.changed()
		}
	}()
	awaitEvent(t, burst, "burst finishing while the host is not reading")
	hooks.release()
	close(p.end)
	if err := run.wait(t); err != nil {
		t.Fatal(err)
	}
	if got := len(run.signals); got != 2 {
		t.Fatalf("host was told %d times; want once for the first change and once for the burst", got)
	}
}

func TestScopeValuesWatchChangedAfterTheWatchEndedDoesNothing(t *testing.T) {
	p := newScopeWatchProvider()
	c, route := scopeWatchPair(t, p, newScopeWatchHooks())
	run := startScopeWatch(t, c, route, "zones")
	open := awaitEvent(t, p.opened, "open watch")
	close(p.end)
	if err := run.wait(t); err != nil {
		t.Fatal(err)
	}
	late := make(chan struct{})
	go func() {
		defer close(late)
		for range 1000 {
			open.changed()
		}
	}()
	awaitEvent(t, late, "late changed calls returning")
	if got := len(run.signals); got != 0 {
		t.Fatalf("host was told %d times by a watch that had ended", got)
	}
}

func TestScopeValuesWatchCancelStopsTheStreamAndTheProvider(t *testing.T) {
	p := newScopeWatchProvider()
	p.joined = make(chan struct{})
	hooks := newScopeWatchHooks()
	c, route := scopeWatchPair(t, p, hooks)
	run := startScopeWatch(t, c, route, "zones")
	awaitEvent(t, p.opened, "open watch")
	run.cancel()
	if err := run.wait(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("watch ended with %v (class %s), want its caller's cancellation", err, resourcev2.ErrorCode(err))
	}
	awaitEvent(t, p.joined, "provider returning")
	if got := testErrorClass(awaitEvent(t, hooks.returned, "watch handler returning")); got != "CANCELLED" {
		t.Fatalf("handler ended with %s", got)
	}
}

// A watch that ends because its caller's context did reports that context's error,
// as ScopeValuesWatcher promises and Client.Features does, and not the transport's
// status for it, which no caller can match with errors.Is.
func TestScopeValuesWatchReportsTheCallersOwnContextError(t *testing.T) {
	p := newScopeWatchProvider()
	c, route := scopeWatchPair(t, p, newScopeWatchHooks())
	accepted := acceptedCatalogContext(context.Background(), t, c, route)
	watch := func(ctx context.Context, t *testing.T) error {
		return c.WatchScopeValues(ctx, route, "zones", func() { t.Error("a watch that never opened signalled") })
	}
	t.Run("cancelled before it opens", func(t *testing.T) {
		ctx, cancel := context.WithCancel(accepted)
		cancel()
		err := watch(ctx, t)
		if !errors.Is(err, context.Canceled) || resourcev2.ErrorCode(err) != "CANCELLED" {
			t.Fatalf("watch ended with %v (class %s)", err, resourcev2.ErrorCode(err))
		}
	})
	t.Run("past its deadline before it opens", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(accepted, time.Now().Add(-time.Second))
		defer cancel()
		err := watch(ctx, t)
		if !errors.Is(err, context.DeadlineExceeded) || resourcev2.ErrorCode(err) != "TIMEOUT" {
			t.Fatalf("watch ended with %v (class %s)", err, resourcev2.ErrorCode(err))
		}
	})
	if p.starts.Load() != 0 {
		t.Fatal("a watch whose context had ended reached the provider")
	}
}

func TestScopeValuesWatchEndsWithTheProvider(t *testing.T) {
	t.Run("a nil return completes the stream", func(t *testing.T) {
		p := newScopeWatchProvider()
		c, route := scopeWatchPair(t, p, newScopeWatchHooks())
		run := startScopeWatch(t, c, route, "zones")
		awaitEvent(t, p.opened, "open watch")
		close(p.end)
		if err := run.wait(t); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("an error reaches the host classified", func(t *testing.T) {
		p := newScopeWatchProvider()
		p.result = resourcev2.NewError("UNAVAILABLE", "scope source unavailable")
		c, route := scopeWatchPair(t, p, newScopeWatchHooks())
		run := startScopeWatch(t, c, route, "zones")
		awaitEvent(t, p.opened, "open watch")
		close(p.end)
		if got := resourcev2.ErrorCode(run.wait(t)); got != "UNAVAILABLE" {
			t.Fatalf("watch ended with %s", got)
		}
	})
}

// The relay finds a signal still queued and the provider's return ready together
// when it is busy sending the first signal as the provider signals again and
// returns, and it then takes either at random. The change queued last must reach
// the host whichever it takes, so the watch is run in that order 64 times: a
// relay that dropped the change on one of the two choices gets through all of
// them with probability 2^-64. TestRelayDeliversWhatTheProducerLeftPendingWhenItReturns
// pins the relay itself.
func TestScopeValuesWatchDeliversTheChangeQueuedWhenTheProviderReturns(t *testing.T) {
	for n := range 64 {
		p := newScopeWatchProvider()
		p.joined = make(chan struct{})
		hooks := newScopeWatchHooks()
		hooks.hold(t)
		c, route := scopeWatchPair(t, p, hooks)
		run := startScopeWatch(t, c, route, "zones")
		open := awaitEvent(t, p.opened, "open watch")
		open.changed() // the relay takes it and waits at the transport with it: the host is slow
		awaitEvent(t, hooks.entered, "first frame at the transport")
		open.changed() // queued behind it
		close(p.end)   // and the provider returns
		awaitEvent(t, p.joined, "provider returning")
		hooks.release()
		if err := run.wait(t); err != nil {
			t.Fatalf("run %d: %v", n, err)
		}
		if got := len(run.signals); got != 2 {
			t.Fatalf("run %d: host was told %d times, want the first change and the one queued before the provider returned", n, got)
		}
	}
}

func TestScopeValuesWatchUnsupportedProviderAnswersUnsupported(t *testing.T) {
	off := &scopeWatchDeclaredOff{}
	off.opened, off.end = make(chan scopeWatchOpen, 1), make(chan struct{})
	for _, tc := range []struct {
		name     string
		provider resourcev2.Provider
	}{
		{"catalog only", &qualifiedProvider{}},
		{"values without a watch", &browserProvider{}},
		{"watch declared off", off},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, route := scopeWatchPair(t, tc.provider, newScopeWatchHooks())
			err := c.WatchScopeValues(
				acceptedCatalogContext(context.Background(), t, c, route), route, "zones",
				func() { t.Error("a provider without the watch signalled") },
			)
			if got := resourcev2.ErrorCode(err); got != "UNSUPPORTED" {
				t.Fatalf("watch answered %s: %v", got, err)
			}
		})
	}
	if off.starts.Load() != 0 {
		t.Fatal("a watch declared off reached the provider")
	}
}

func TestScopeValuesWatchAdmission(t *testing.T) {
	p := newScopeWatchProvider()
	c, route := scopeWatchPair(t, p, newScopeWatchHooks())
	accepted := acceptedCatalogContext(context.Background(), t, c, route)
	for _, tc := range []struct {
		name      string
		ctx       context.Context
		dimension string
		changed   func()
		want      string
	}{
		{"no accepted catalog", context.Background(), "zones", func() {}, "RESET_REQUIRED"},
		{"stale catalog", resourcev2.WithCatalogRevision(context.Background(), "stale"), "zones", func() {}, "RESET_REQUIRED"},
		{"no dimension", accepted, "", func() {}, "INVALID_REQUEST"},
		{"no callback", accepted, "zones", nil, "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resourcev2.ErrorCode(c.WatchScopeValues(tc.ctx, route, tc.dimension, tc.changed)); got != tc.want {
				t.Fatalf("watch answered %s, want %s", got, tc.want)
			}
		})
	}
	if p.starts.Load() != 0 {
		t.Fatal("a rejected watch reached the provider")
	}
}

func scopeWatchTraits(t *testing.T, c *Client) resourcev2.FeatureSet {
	t.Helper()
	features, err := c.Features(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return features
}

func TestScopeValuesWatchIsNegotiatedOnlyWhenImplemented(t *testing.T) {
	off := &scopeWatchDeclaredOff{}
	for _, tc := range []struct {
		name     string
		provider resourcev2.Provider
		want     bool
	}{
		{"catalog only", &countProvider{}, false},
		{"values without a watch", &browserProvider{}, false},
		{"watch", newScopeWatchProvider(), true},
		{"watch declared off", off, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := scopeWatchPair(t, tc.provider, newScopeWatchHooks())
			features := scopeWatchTraits(t, c)
			if got := features.Has(resourcev2.FeatureScopeValuesWatch); got != tc.want {
				t.Fatalf("watch advertised %v, want %v in %v", got, tc.want, features.Traits)
			}
			if tc.want && !features.Has(resourcev2.FeatureScopeValues) {
				t.Fatalf("watch advertised without the values it invalidates: %v", features.Traits)
			}
		})
	}
}

// rawFeatures is the Features call of a host that does not use this package's
// Client: it announces exactly the metadata it is given.
func rawFeatures(t *testing.T, conn grpc.ClientConnInterface, announced ...string) []resourcev2.Feature {
	t.Helper()
	ctx := context.Background()
	for _, value := range announced {
		ctx = metadata.AppendToOutgoingContext(ctx, "omniview-resource-feature-extensions", value)
	}
	var out resourcepb.Response
	err := conn.Invoke(
		ctx,
		resourcepb.ResourceProvider_Call_FullMethodName,
		&resourcepb.Request{
			Version:   contract.ResourceWire,
			Operation: &resourcepb.Request_Features{Features: &resourcepb.FeatureRequest{}},
		},
		&out,
	)
	if err != nil {
		t.Fatal(err)
	}
	var traits []resourcev2.Feature
	for _, trait := range out.GetFeatures().GetTraits() {
		traits = append(traits, resourcev2.Feature(trait))
	}
	return traits
}

func TestScopeValuesWatchTraitReachesOnlyAHostThatAnnouncedIt(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, newScopeWatchProvider())
	conn := pipe(t, s)

	// A host built before the trait existed announces nothing, and refuses a
	// plugin that advertises a trait it does not know.
	if err := legacyValidateFeatures(resourcev2.FeatureSet{
		Traits: []resourcev2.Feature{"scopeValues", "scopeValuesWatch"},
	}); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("the old reader no longer refuses an unknown trait, so this proves nothing: %v", err)
	}
	old := rawFeatures(t, conn)
	if err := legacyValidateFeatures(resourcev2.FeatureSet{Traits: old}); err != nil {
		t.Fatalf("an old host would refuse the plugin: %v (%v)", err, old)
	}
	if !slices.Contains(old, "scopeValues") || slices.Contains(old, "scopeValuesWatch") {
		t.Fatalf("an old host was told %v", old)
	}

	// A host that announces the trait is told.
	if got := rawFeatures(t, conn, "scopeValuesWatch"); !slices.Contains(got, "scopeValuesWatch") {
		t.Fatalf("a host that announced the trait was told %v", got)
	}
	if got, err := NewClient(conn).Features(context.Background()); err != nil || !got.Has(resourcev2.FeatureScopeValuesWatch) {
		t.Fatalf("the SDK's own client does not announce the trait: %v, %v", got.Traits, err)
	}
}

// announcementOf is an announcement of the watch trait that is exactly size bytes
// long, as a host that pads its announcement with names this plugin does not know.
func announcementOf(size int) string {
	const name = ",scopeValuesWatch"
	return strings.Repeat("x", size-len(name)) + name
}

func TestFeatureAnnouncementIsReadLeniently(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, newScopeWatchProvider())
	conn := pipe(t, s)
	for _, tc := range []struct {
		name      string
		announced []string
		want      bool
	}{
		{"nothing", nil, false},
		{"empty", []string{""}, false},
		{"unknown traits only", []string{"futureTrait,anotherTrait"}, false},
		{"exact name", []string{"scopeValuesWatch"}, true},
		{"among unknown traits", []string{"futureTrait, scopeValuesWatch,,scopeValuesWatch"}, true},
		{"on a second header", []string{"futureTrait", "scopeValuesWatch"}, true},
		{"another case", []string{"SCOPEVALUESWATCH"}, false},
		{"far too long", []string{strings.Repeat("x", 64<<10) + ",scopeValuesWatch"}, false},
		{"at the documented cap of 1024 bytes", []string{announcementOf(1024)}, true},
		{"a byte over the cap", []string{announcementOf(1025)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rawFeatures(t, conn, tc.announced...)
			if err := resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: got}); err != nil {
				t.Fatalf("the announcement changed what a valid Features call answers: %v", err)
			}
			if has := slices.Contains(got, "scopeValuesWatch"); has != tc.want {
				t.Fatalf("watch advertised %v, want %v", has, tc.want)
			}
		})
	}
}

// legacyScopePlugin is a plugin built on an SDK that predates the scope watch:
// it advertises the traits such a plugin advertises, ignores request metadata it
// does not know, and serves no scope watch.
type legacyScopePlugin struct {
	resourcepb.UnimplementedResourceProviderServer

	announced chan []string
}

func (p *legacyScopePlugin) Call(ctx context.Context, _ *resourcepb.Request) (*resourcepb.Response, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	p.announced <- md.Get("omniview-resource-feature-extensions")
	return &resourcepb.Response{
		Version: contract.ResourceWire,
		Result: &resourcepb.Response_Features{Features: &resourcepb.FeatureSet{
			Traits: []string{"connectionBrowser", "scopeValues"},
		}},
	}, nil
}

func TestScopeValuesWatchAgainstAPluginThatPredatesIt(t *testing.T) {
	plugin := &legacyScopePlugin{announced: make(chan []string, 1)}
	s := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(s, plugin)
	ancillary := resourcepb.ResourceAncillary_ServiceDesc
	ancillary.Streams = ancillary.Streams[:3]
	s.RegisterService(&ancillary, resourcepb.UnimplementedResourceAncillaryServer{})
	c := NewClient(pipe(t, s))

	features, err := c.Features(context.Background())
	if err != nil || !features.Has(resourcev2.FeatureScopeValues) || features.Has(resourcev2.FeatureScopeValuesWatch) {
		t.Fatalf("the plugin was not admitted as it is: %v, %v", features.Traits, err)
	}
	if got := awaitEvent(t, plugin.announced, "Features call"); !slices.Equal(got, []string{thisSDKAnnounces}) {
		t.Fatalf("the host announced %v to the plugin", got)
	}
	err = c.WatchScopeValues(
		context.Background(), resourcev2.AccessRoute{Connection: "explicit"}, "zones",
		func() { t.Error("a plugin without the watch signalled") },
	)
	if got := resourcev2.ErrorCode(err); got != "UNSUPPORTED" {
		t.Fatalf("a watch the plugin does not serve answered %s: %v", got, err)
	}
}

// scopeEventServer serves scope watches with whatever the test makes it send.
type scopeEventServer struct {
	resourcepb.UnimplementedResourceAncillaryServer

	send func(resourcepb.ResourceAncillary_WatchScopeValuesServer) error
}

func (s *scopeEventServer) WatchScopeValues(
	_ *resourcepb.AncillaryRequest,
	stream resourcepb.ResourceAncillary_WatchScopeValuesServer,
) error {
	return s.send(stream)
}

func TestScopeValuesWatchHostAdmitsOnlyConformingEvents(t *testing.T) {
	unknownField := &resourcepb.ScopeValuesStreamEvent{Version: contract.ResourceWire}
	unknownField.ProtoReflect().SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 9, protowire.VarintType), 1))
	for _, tc := range []struct {
		name  string
		event *resourcepb.ScopeValuesStreamEvent
	}{
		{"another wire version", &resourcepb.ScopeValuesStreamEvent{Version: contract.ResourceWire + 1}},
		{"a field the contract does not have", unknownField},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer()
			resourcepb.RegisterResourceAncillaryServer(s, &scopeEventServer{
				send: func(stream resourcepb.ResourceAncillary_WatchScopeValuesServer) error { return stream.Send(tc.event) },
			})
			c := NewClient(pipe(t, s))
			err := c.WatchScopeValues(
				context.Background(), resourcev2.AccessRoute{Connection: "explicit"}, "zones",
				func() { t.Error("a frame outside the contract signalled") },
			)
			if got := resourcev2.ErrorCode(err); got != "UNSUPPORTED" {
				t.Fatalf("watch answered %s: %v", got, err)
			}
		})
	}
}

// endedStreamConn is a connection whose server ended every stream before the
// request could be sent, as a server does that has no such method: gRPC reports
// io.EOF from the send and keeps the status for the first receive. Unary calls go
// to the real connection beneath it.
type endedStreamConn struct {
	grpc.ClientConnInterface

	status error
}

func (c endedStreamConn) NewStream(
	context.Context,
	*grpc.StreamDesc,
	string,
	...grpc.CallOption,
) (grpc.ClientStream, error) {
	return endedStream{status: c.status}, nil
}

type endedStream struct {
	grpc.ClientStream

	status error
}

func (endedStream) SendMsg(any) error { return io.EOF }

func (endedStream) CloseSend() error { return nil }

func (s endedStream) RecvMsg(any) error { return s.status }

// endedClass is how a watch's error reads to a host: its resource classification,
// or the code of the bare transport status a watch passes on when the server
// gave it none.
func endedClass(err error) string {
	var typed *resourcev2.ResourceOperationError
	if errors.As(err, &typed) {
		return resourcev2.ErrorCode(err)
	}
	return status.Code(err).String()
}

// Every watch opens its stream through openStream, and a server that ended the
// stream first makes the send report io.EOF: the status of the stream is the
// receive's to tell, for each of them.
func TestWatchesReportTheStatusOfAStreamTheServerEndedFirst(t *testing.T) {
	route := resourcev2.AccessRoute{Connection: "explicit"}
	openScopeValues := func(t *testing.T, c *Client) error {
		return c.WatchScopeValues(context.Background(), route, "zones", func() { t.Error("an ended stream signalled") })
	}
	openConnections := func(_ *testing.T, c *Client) error {
		return c.WatchConnections(context.Background(), make(chan []types.Connection, 1))
	}
	openActions := func(t *testing.T, c *Client) error {
		return c.StreamAction(
			acceptedCatalogContext(context.Background(), t, c, actionInput().Route),
			actionInput(),
			make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 1),
		)
	}
	missing := status.Error(codes.Unimplemented, "unknown method")
	refused := legacyWire(t, "RESET_REQUIRED", codes.FailedPrecondition)
	for _, tc := range []struct {
		name   string
		open   func(*testing.T, *Client) error
		status error
		want   string
	}{
		{"scope values, no such method", openScopeValues, missing, "UNSUPPORTED"},
		{"scope values, a classified refusal", openScopeValues, refused, "RESET_REQUIRED"},
		{"connections, no such method", openConnections, missing, "Unimplemented"},
		{"connections, a classified refusal", openConnections, refused, "RESET_REQUIRED"},
		{"actions, no such method", openActions, missing, "Unimplemented"},
		{"actions, a classified refusal", openActions, refused, "RESET_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer()
			RegisterServer(s, &streamProvider{})
			c := NewClient(endedStreamConn{ClientConnInterface: pipe(t, s), status: tc.status})
			err := tc.open(t, c)
			if got := endedClass(err); got != tc.want {
				t.Fatalf("watch answered %s, want %s: %v", got, tc.want, err)
			}
		})
	}
}
