package logsv2

import (
	"context"
	"errors"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/omniviewdev/plugin-sdk/pkg/interceptors"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// grpcConn serves a registered service on an in-memory listener the way a plugin serves its
// capabilities, and returns a client connection that carries the caller's plugin context.
func grpcConn(t *testing.T, register func(*grpc.Server)) *grpc.ClientConn {
	t.Helper()
	server := grpc.NewServer(
		grpc.MaxRecvMsgSize(resourceplugin.MaxWireBytes),
		grpc.MaxSendMsgSize(resourceplugin.MaxWireBytes),
		grpc.ChainUnaryInterceptor(interceptors.UnaryPluginContext()),
		grpc.ChainStreamInterceptor(interceptors.StreamPluginContext()),
	)
	register(server)
	listener := bufconn.Listen(1 << 20)
	go func() {
		if err := server.Serve(listener); err != nil {
			t.Errorf("serve logs: %v", err)
		}
	}()
	connection, err := grpc.NewClient(
		"passthrough:///logs",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithUnaryInterceptor(
			func(ctx context.Context, method string, request, response any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, options ...grpc.CallOption) error {
				if pc := types.PluginContextFromContext(ctx); pc != nil {
					pairs := []string{"omniview-request-id", pc.RequestID, "omniview-requester-id", pc.RequesterID}
					if pc.Connection != nil {
						pairs = append(pairs, "omniview-connection-id", pc.Connection.ID)
					}
					ctx = metadata.AppendToOutgoingContext(ctx, pairs...)
				}
				return invoke(ctx, method, request, response, cc, options...)
			},
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close(); server.Stop(); listener.Close() })
	return connection
}

// collector reads the output a client delivers, moving the fake clock when nothing comes, so
// that batches that wait for their delay are sent.
type collector struct {
	t       *testing.T
	r       *rig
	out     <-chan StreamOutput
	mu      sync.Mutex
	outputs []StreamOutput
	closed  bool
}

func (c *collector) until(what string, cond func(outputs []StreamOutput) bool) []StreamOutput {
	c.t.Helper()
	return c.wait(what, cond, true)
}

// afterEnd reads the output that follows the end of the session without moving the fake clock: the clock belongs
// to the session's scheduler, which is gone, and nothing that comes after the end waits for it.
func (c *collector) afterEnd(what string, cond func(outputs []StreamOutput) bool) {
	c.t.Helper()
	c.wait(what, cond, false)
}

func (c *collector) wait(what string, cond func(outputs []StreamOutput) bool, clocked bool) []StreamOutput {
	c.t.Helper()
	deadline := time.Now().Add(mustHappen)
	for {
		c.mu.Lock()
		have := slices.Clone(c.outputs)
		closed := c.closed
		c.mu.Unlock()
		if cond(have) {
			return have
		}
		if closed || time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for %s (stream closed: %v)", what, closed)
		}
		idle := time.After(time.Until(deadline))
		if clocked {
			idle = time.After(time.Millisecond)
		}
		select {
		case o, ok := <-c.out:
			c.mu.Lock()
			if ok {
				c.outputs = append(c.outputs, o)
			} else {
				c.closed = true
			}
			c.mu.Unlock()
		case <-idle:
			if clocked {
				c.r.advance(BatchDelay)
			}
		}
	}
}

func hasEvent(outputs []StreamOutput, t EventType, match func(Event) bool) bool {
	for _, o := range outputs {
		if o.Event != nil && o.Event.Type == t && (match == nil || match(*o.Event)) {
			return true
		}
	}
	return false
}

func TestAClientDrivesASessionOverGRPCFromItsCreationToItsEnd(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2, notDefault)}, withoutStream())
	conn := grpcConn(t, func(s *grpc.Server) { RegisterLogPluginServer(s, &PluginServer{Impl: r.m}) })
	client := NewPluginClient(conn)
	pctx := types.NewPluginContext(context.Background(), "log", nil, nil, nil)

	resources, err := client.GetSupportedResources(pctx)
	if err != nil || len(resources) != 1 || resources[0].Resource != "workload" || resources[0].LimitCeiling != SDKLimitCeiling ||
		len(resources[0].Dimensions) != 3 || len(resources[0].Options) != 3 || resources[0].Options[2].Kind != OptionTail {
		t.Fatalf("resources %+v %v", resources, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, err := client.Stream(ctx, make(chan StreamInput))
	if err != nil {
		t.Fatal(err)
	}
	col := &collector{t: t, r: r, out: out}

	// A session on a resource with a body, a selection, a limit and options.
	body := &resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
		"name": {Kind: "string", String: "w1"},
		"spec": {Kind: "map", Map: map[string]resourcev2.Value{"replicas": {Kind: "int64", Int: "3"}}},
	}}
	since := time.Date(2026, 1, 1, 0, 0, 0, 123456000, time.UTC)
	session, err := client.CreateSession(pctx, CreateSessionOptions{
		Origins:   []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1", ResourceData: body}},
		Selection: DefaultSelection(),
		Limit:     3,
		Options:   LogSessionOptions{Follow: true, TailBudget: 300, SinceTime: &since},
	})
	if err != nil {
		t.Fatal(err)
	}
	if session.ID == "" || session.Summary.Limit != 3 || known(session.Summary.Total) != 2 || known(session.Summary.Selected) != 1 ||
		len(session.Sources) != 2 || session.Options.TailBudget != 300 || session.Options.SinceTime == nil ||
		!session.Options.SinceTime.Equal(since) || session.CreatedAt.IsZero() ||
		len(session.Origins) != 1 || session.Origins[0].ResourceID != "w1" {
		t.Fatalf("session %+v", session)
	}
	r.mu.Lock()
	sent := r.requests[0].Origin.ResourceData
	r.mu.Unlock()
	if !reflect.DeepEqual(sent, body) {
		t.Fatalf("the resolver got the body %+v, want %+v", sent, body)
	}
	r.mu.Lock()
	r.session = session.ID
	r.mu.Unlock()

	// Lines come as batches whose first use of an n carries its entry.
	r.waitOpens("a", 1)
	if req := r.kind.opened("a")[0]; req.TailLines != 300 || req.SinceTime == nil || !req.SinceTime.Equal(since) {
		t.Fatalf("the first opening asks for %d lines since %v", req.TailLines, req.SinceTime)
	}
	stream := r.waitStreams("a", 1)
	stream.Feed(timestamped(1, 123456000, "hello"), "plain")
	got := col.until("the batch", func(outputs []StreamOutput) bool {
		for _, o := range outputs {
			if o.Batch != nil && len(o.Batch.Lines) == 2 {
				return true
			}
		}
		return false
	})
	var batch *LogLineBatch
	for _, o := range got {
		if o.SessionID != session.ID {
			t.Fatalf("output of session %q", o.SessionID)
		}
		if o.Batch != nil {
			batch = o.Batch
		}
	}
	if len(batch.Sources) != 1 || batch.Sources[0].Ref.ID != "a" || batch.Sources[0].Label != "a" || batch.Sources[0].Labels["pod"] != "a" ||
		batch.Sources[0].N != batch.Lines[0].N || string(batch.Lines[0].Content) != "hello" || batch.Lines[0].TimestampMicros != micros(1, 123456000) ||
		string(batch.Lines[1].Content) != "plain" || batch.Lines[1].TimestampMicros != 0 {
		t.Fatalf("batch %+v", batch)
	}
	col.until("the events", func(outputs []StreamOutput) bool {
		return hasEvent(outputs, EventSessionReady, nil) &&
			hasEvent(outputs, EventSourceState, func(e Event) bool {
				return e.Source.Ref.ID == "a" && e.Source.State == StateStreaming && e.Source.Selected
			})
	})

	// A pin on a source outside the default rule, and a higher limit.
	res, err := client.UpdateSelection(pctx, session.ID, defaultPlus("b"), 5)
	if err != nil || res.Limit != 5 || res.Revision <= session.Summary.Revision {
		t.Fatalf("update %+v %v", res, err)
	}
	r.waitOpens("b", 1)
	col.until("the summary of the update", func(outputs []StreamOutput) bool {
		return hasEvent(outputs, EventSummary, func(e Event) bool { return e.Summary.Revision >= res.Revision && known(e.Summary.Selected) == 2 })
	})

	// The catalog, paged, with facets, and the values of a dimension.
	page, err := client.ListSources(pctx, session.ID, ListSourcesRequest{Text: "B", Limit: 10})
	if err != nil || len(page.Sources) != 1 || page.Sources[0].Ref.ID != "b" || !page.Sources[0].Pinned ||
		page.Total == nil || *page.Total != 2 || page.Matching == nil || *page.Matching != 1 || len(page.Facets) != 3 {
		t.Fatalf("page %+v %v", page, err)
	}
	values, err := client.ListFacetValues(pctx, session.ID, FacetValuesRequest{Key: "pod"})
	if err != nil || !reflect.DeepEqual(values.Values, []FacetValue{facetValue("a", 1), facetValue("b", 1)}) {
		t.Fatalf("values %v %v", describeFacetValues(values.Values), err)
	}
	snapshot, err := client.GetSession(pctx, session.ID)
	if err != nil || known(snapshot.Summary.Selected) != 2 || snapshot.Status == SessionEnded {
		t.Fatalf("snapshot %+v %v", snapshot, err)
	}
	if all, err := client.ListSessions(pctx); err != nil || len(all) != 1 || all[0].ID != session.ID {
		t.Fatalf("sessions %+v %v", all, err)
	}

	// The end carries its cause, and a session that is gone says so with its class.
	if err := client.CloseSession(pctx, session.ID); err != nil {
		t.Fatal(err)
	}
	col.afterEnd("the end", func(outputs []StreamOutput) bool {
		return hasEvent(outputs, EventSessionEnded, func(e Event) bool { return e.Cause == EndClosed })
	})
	if _, err := client.GetSession(pctx, session.ID); resourcev2.ErrorCode(err) != "NOT_FOUND" {
		t.Fatalf("a closed session: %v", err)
	}
	cancel()
	col.afterEnd("the stream to close", func([]StreamOutput) bool {
		col.mu.Lock()
		defer col.mu.Unlock()
		return col.closed
	})
}

func TestAClientTellsTheHostThatItsStreamBroke(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withoutStream())
	server := grpc.NewServer()
	RegisterLogPluginServer(server, &PluginServer{Impl: r.m})
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///logs", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	out, err := NewPluginClient(conn).Stream(context.Background(), make(chan StreamInput))
	if err != nil {
		t.Fatal(err)
	}
	server.Stop() // the plugin went away
	deadline := time.After(mustHappen)
	for {
		select {
		case o, ok := <-out:
			if !ok {
				t.Fatal("the stream closed without telling why")
			}
			if o.Err != nil {
				return
			}
		case <-deadline:
			t.Fatal("the host was not told that the stream broke")
		}
	}
}

// fakeProvider scripts a provider for the tests of what the transport guarantees.
type fakeProvider struct {
	Provider
	mu       sync.Mutex
	create   func(CreateSessionOptions) (*Session, error)
	closed   []string
	closeErr error
	created  []CreateSessionOptions
	updated  []string
}

func (f *fakeProvider) CreateSession(_ *types.PluginContext, opts CreateSessionOptions) (*Session, error) {
	f.mu.Lock()
	f.created = append(f.created, opts)
	f.mu.Unlock()
	return f.create(opts)
}

func (f *fakeProvider) CloseSession(_ *types.PluginContext, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, id)
	return f.closeErr
}

func (f *fakeProvider) UpdateSelection(_ *types.PluginContext, id string, _ SourceSelection, _ int32) (SelectionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = append(f.updated, id)
	return SelectionResult{Revision: 2, Limit: 20}, nil
}

func okSession(id string) *Session {
	return &Session{ID: id, Status: SessionActive, CreatedAt: time.Now(), Summary: Summary{Limit: 20, Ceiling: 100}}
}

func rawClient(t *testing.T, provider Provider) (logsv2pb.LogPluginClient, *PluginClient) {
	t.Helper()
	conn := grpcConn(t, func(s *grpc.Server) { RegisterLogPluginServer(s, &PluginServer{Impl: provider}) })
	return logsv2pb.NewLogPluginClient(conn), NewPluginClient(conn)
}

func connectionContext(id string) *types.PluginContext {
	pc := types.NewPluginContext(context.Background(), "log", nil, nil, nil)
	pc.Connection = &types.Connection{ID: id}
	pc.RequestID = "request-1"
	return pc
}

func TestACreateRequestWhoseRouteIsNotTheCallersConnectionIsRefusedBeforeTheProviderSeesIt(t *testing.T) {
	provider := &fakeProvider{create: func(CreateSessionOptions) (*Session, error) { return okSession("s"), nil }}
	raw, client := rawClient(t, provider)

	// The client refuses it before it is sent.
	_, err := client.CreateSession(connectionContext("c1"), CreateSessionOptions{
		Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w", Route: &resourcev2.AccessRoute{Connection: "other"}}},
	})
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("client: %v", err)
	}
	// The server refuses a request that was forged, whatever the client does.
	ctx := metadata.AppendToOutgoingContext(context.Background(), "omniview-request-id", "r", "omniview-connection-id", "c1")
	_, err = raw.CreateSession(ctx, &logsv2pb.CreateSessionRequest{Origins: []*logsv2pb.SourceOrigin{{
		ResourceKey: "workload", ResourceId: "w", Route: &resourcepb.AccessRoute{Connection: "other"},
	}}})
	if resourcev2.ErrorCode(resourceplugin.ResourceDomainError(err)) != "INVALID_REQUEST" {
		t.Fatalf("server: %v", err)
	}
	if len(provider.created) != 0 {
		t.Fatal("a request that named another connection reached the provider")
	}
}

func TestTheServerAdmitsTheWireOfACreateRequestBeforeItIsDecoded(t *testing.T) {
	provider := &fakeProvider{create: func(CreateSessionOptions) (*Session, error) { return okSession("s"), nil }}
	raw, _ := rawClient(t, provider)
	entry := func(key string) *resourcepb.ValueEntry {
		return &resourcepb.ValueEntry{Key: key, Value: &resourcepb.Value{Selection: &resourcepb.Value_StringValue{StringValue: "x"}}}
	}
	withBody := func(entries ...*resourcepb.ValueEntry) *logsv2pb.CreateSessionRequest {
		return &logsv2pb.CreateSessionRequest{Origins: []*logsv2pb.SourceOrigin{{
			ResourceKey: "workload", ResourceId: "w",
			ResourceData: &resourcepb.Value{Selection: &resourcepb.Value_MapValue{MapValue: &resourcepb.MapValue{Entries: entries}}},
		}}}
	}
	unknown := withBody(entry("k"))
	unknown.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01}) // a field this contract does not have

	for name, c := range map[string]struct {
		req  *logsv2pb.CreateSessionRequest
		want string
	}{
		"a map key twice":   {withBody(entry("k"), entry("k")), "INVALID_REQUEST"},
		"a field it lacks":  {unknown, "UNSUPPORTED"},
		"a valid body":      {withBody(entry("k"), entry("j")), ""},
		"no field but ones": {&logsv2pb.CreateSessionRequest{Origins: []*logsv2pb.SourceOrigin{{ResourceKey: "workload"}}}, ""},
	} {
		_, err := raw.CreateSession(context.Background(), c.req)
		got := ""
		if err != nil {
			got = resourcev2.ErrorCode(resourceplugin.ResourceDomainError(err))
		}
		if got != c.want {
			t.Errorf("%s: got %q (%v), want %q", name, got, err, c.want)
		}
	}
}

// repliesWithAField is a server that answers a create request with a session and a field that
// the contract does not have.
type repliesWithAField struct {
	logsv2pb.UnimplementedLogPluginServer
}

func (repliesWithAField) CreateSession(context.Context, *logsv2pb.CreateSessionRequest) (*logsv2pb.CreateSessionResponse, error) {
	reply := &logsv2pb.CreateSessionResponse{Session: &logsv2pb.Session{
		Id: "44444444-4444-4444-8444-444444444444", CreatedAt: timestamppb.Now(),
	}}
	reply.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
	return reply, nil
}

// A plugin newer than its host may add a field to a session; the reply of a create call is read
// like every other reply, leniently.
func TestTheClientReadsAReplyThatCarriesAFieldItDoesNotKnow(t *testing.T) {
	conn := grpcConn(t, func(s *grpc.Server) { logsv2pb.RegisterLogPluginServer(s, repliesWithAField{}) })
	session, err := NewPluginClient(conn).CreateSession(connectionContext("c1"), CreateSessionOptions{
		Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w"}},
	})
	if err != nil || session.ID != "44444444-4444-4444-8444-444444444444" {
		t.Fatalf("session %+v, err %v", session, err)
	}
}

// A host newer than its plugin may set a field that restricts a selection: an update that the
// plugin cannot read whole is refused, not applied without it.
func TestAnUpdateRequestWithAFieldThePluginDoesNotKnowIsRefusedAndNotApplied(t *testing.T) {
	provider := &fakeProvider{}
	raw, _ := rawClient(t, provider)
	req := &logsv2pb.UpdateSelectionRequest{SessionId: "s"}
	req.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
	_, err := raw.UpdateSelection(context.Background(), req)
	if got := resourcev2.ErrorCode(resourceplugin.ResourceDomainError(err)); got != "UNSUPPORTED" {
		t.Fatalf("got %q (%v), want UNSUPPORTED", got, err)
	}
	if len(provider.updated) != 0 {
		t.Fatal("an update the plugin could not read whole was applied")
	}
}

func TestAnOversizedCreateRequestIsRefusedBeforeItIsSent(t *testing.T) {
	provider := &fakeProvider{create: func(CreateSessionOptions) (*Session, error) { return okSession("s"), nil }}
	_, client := rawClient(t, provider)
	_, err := client.CreateSession(connectionContext("c1"), CreateSessionOptions{
		Origins: []SourceOrigin{{
			ResourceKey: "workload", ResourceID: "w",
			ResourceData: &resourcev2.Value{Kind: "string", String: strings.Repeat("x", 17<<20)},
		}},
	})
	if resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("got %v, want RESOURCE_LIMIT", err)
	}
	if len(provider.created) != 0 {
		t.Fatal("an oversized request reached the provider")
	}
}

func TestASessionWhoseReplyCannotBeReturnedIsClosed(t *testing.T) {
	huge := okSession("11111111-1111-4111-8111-111111111111")
	huge.EndMessage = strings.Repeat("x", 33<<20)
	provider := &fakeProvider{create: func(CreateSessionOptions) (*Session, error) { return huge, nil }}
	_, client := rawClient(t, provider)
	_, err := client.CreateSession(connectionContext("c1"), CreateSessionOptions{
		Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w"}},
	})
	if resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("got %v, want RESOURCE_LIMIT", err)
	}
	if !slices.Equal(provider.closed, []string{huge.ID}) {
		t.Fatalf("the provider closed %v: the session whose reply was refused must be closed", provider.closed)
	}

	// A close that fails is not hidden behind the refusal.
	provider.closeErr = errors.New("native detail")
	_, err = client.CreateSession(connectionContext("c1"), CreateSessionOptions{
		Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w"}},
	})
	if resourcev2.ErrorCode(err) != "INTERNAL" || strings.Contains(err.Error(), "native detail") {
		t.Fatalf("got %v, want INTERNAL without the native text", err)
	}
}

func TestTheClientRefusesAReplyForAnotherSession(t *testing.T) {
	const asked = "22222222-2222-4222-8222-222222222222"
	provider := &fakeProvider{create: func(CreateSessionOptions) (*Session, error) {
		return okSession("33333333-3333-4333-8333-333333333333"), nil
	}}
	_, client := rawClient(t, provider)
	_, err := client.CreateSession(connectionContext("c1"), CreateSessionOptions{
		SessionID: asked, Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w"}},
	})
	if resourcev2.ErrorCode(err) != "PROVIDER_ERROR" {
		t.Fatalf("got %v, want PROVIDER_ERROR", err)
	}
}

func TestTheClassOfAnErrorCrossesTheWire(t *testing.T) {
	provider := &fakeProvider{create: func(CreateSessionOptions) (*Session, error) {
		return nil, resourcev2.NewError("FORBIDDEN", "No logs for you.")
	}}
	_, client := rawClient(t, provider)
	_, err := client.CreateSession(connectionContext("c1"), CreateSessionOptions{
		Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w"}},
	})
	if resourcev2.ErrorCode(err) != "FORBIDDEN" {
		t.Fatalf("got %v, want FORBIDDEN", err)
	}
}

func TestAStreamMessageCarriesEveryFieldOfALineAndAnEvent(t *testing.T) {
	batch := &LogLineBatch{
		Sources: []SourceEntry{{N: 7, Ref: SourceRef{Origin: 2, ID: "id"}, Label: "label", Labels: map[string]string{"k": "v"}, Replay: true}},
		Lines: []LogLine{{
			N: 7, TimestampMicros: -5, Content: []byte("text"), Level: LogLevelWarn, Origin: LogLineOriginSystem, Replay: true,
		}},
	}
	got := streamOutputFromProto(streamOutputToProto(&StreamOutput{SessionID: "s", Batch: batch}))
	if !reflect.DeepEqual(got.Batch, batch) || got.SessionID != "s" {
		t.Fatalf("batch %+v", got.Batch)
	}
	for _, ev := range []Event{
		{Type: EventSourceState, Source: SourceInfo{
			Ref: SourceRef{ID: "a"}, Kind: "k", Label: "l", Labels: map[string]string{"a": "b"}, Default: true, State: StateFailed,
			WaitingReason: WaitingBreaker, FailureCode: "FORBIDDEN", FailureMessage: "m", Selected: true, Pinned: true,
		}},
		{Type: EventSourceState, Source: SourceInfo{
			Ref: SourceRef{ID: "b"}, Kind: "k", Label: "l", State: StateEnded, EndedMessage: "No previous instance", Selected: true,
		}},
		{Type: EventSourceCaughtUp, Ref: SourceRef{Origin: 1, ID: "a"}},
		{Type: EventSummary, Summary: Summary{
			Total: new(1), Selected: new(2), Streaming: 3, Waiting: new(4), Pending: new(5), Failed: new(6),
			FailureClass: "c", Limit: 7, Ceiling: 8, Revision: 9,
		}},
		{Type: EventSessionReady},
		{Type: EventSessionEnded, Cause: EndConnectionLost, Message: "gone"},
	} {
		out := streamOutputFromProto(streamOutputToProto(&StreamOutput{SessionID: "s", Event: &ev}))
		if out.Event == nil || !reflect.DeepEqual(*out.Event, ev) {
			t.Errorf("event %+v came back as %+v", ev, out.Event)
		}
	}
	// A message from a newer plugin that this reader does not know is not read as another message.
	unknown := &logsv2pb.StreamOutput{SessionId: "s"}
	if out := streamOutputFromProto(unknown); out.Batch != nil || out.Event != nil {
		t.Fatalf("an empty payload came back as %+v", out)
	}
	if proto.Size(streamOutputToProto(&StreamOutput{SessionID: "s", Event: &Event{Type: EventSessionReady}})) == 0 {
		t.Fatal("a ready event encodes to nothing")
	}
}

// A host that opens a second stream while one is open is refused, with the class that says so,
// and the first stream keeps its sessions.
func TestASecondStreamOverGRPCIsRefusedWithItsClassAndTheFirstKeepsItsSessions(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withoutStream())
	conn := grpcConn(t, func(s *grpc.Server) { RegisterLogPluginServer(s, &PluginServer{Impl: r.m}) })
	client := NewPluginClient(conn)
	pctx := types.NewPluginContext(context.Background(), "log", nil, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, err := client.Stream(ctx, make(chan StreamInput))
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.CreateSession(pctx, CreateSessionOptions{
		Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1"}}, Selection: DefaultSelection(),
		Options: LogSessionOptions{Follow: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	second, err := client.Stream(ctx2, make(chan StreamInput))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case o, ok := <-second:
		if !ok || resourcev2.ErrorCode(o.Err) != "CONFLICT" {
			t.Fatalf("the second stream got %+v (open: %v), want an error of the class CONFLICT", o, ok)
		}
	case <-time.After(mustHappen):
		t.Fatal("the second stream was neither served nor refused")
	}
	cancel2()
	if _, err := client.GetSession(pctx, session.ID); err != nil {
		t.Fatalf("the end of the refused stream closed the session of the first: %v", err)
	}
	_ = first
}
