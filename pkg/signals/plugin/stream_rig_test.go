package signalsplugin_test

import (
	"context"
	"errors"
	"io"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// pipeConn is a connection whose streams are served in the process by a Server: the host's Client on one end and the
// plugin's handler on the other, with the bytes of each message marshaled on one side and admitted and decoded on the
// other, as the wire does. Nothing in it is a timer, so a test in a synctest bubble sees only what the code does.
type pipeConn struct {
	server *signalsplugin.Server
	// serverErr receives what each handler returned.
	serverErr chan error
	// toServer is what the host sent, for a test that reads the stream itself.
	tap func(*signalspb.OpenInput)
	// raw, when set, is what the next stream's server side reads, as bytes, in place of the host.
	mu      sync.Mutex
	streams []*pipeStream
}

func (c *pipeConn) Invoke(context.Context, string, any, any, ...grpc.CallOption) error {
	return status.Error(codes.Unimplemented, "no unary calls on a pipe")
}

// pipeStream is the two ends of one stream.
type pipeStream struct {
	toServer, toClient chan []byte
	clientCtx          context.Context
	serverCtx          context.Context
	serverCancel       context.CancelFunc
	handlerDone        chan struct{}
	handlerErr         error
	sent               []*signalspb.OpenInput
	mu                 sync.Mutex
}

func (c *pipeConn) NewStream(
	ctx context.Context, _ *grpc.StreamDesc, _ string, _ ...grpc.CallOption,
) (grpc.ClientStream, error) {
	s := newPipeStream(ctx)
	c.mu.Lock()
	c.streams = append(c.streams, s)
	c.mu.Unlock()
	go func() {
		err := c.server.Open(&serverEnd{s})
		s.handlerErr = err
		s.serverCancel()
		close(s.toClient)
		close(s.handlerDone)
		if c.serverErr != nil {
			c.serverErr <- err
		}
	}()
	return &clientEnd{s: s, tap: c.tap}, nil
}

func newPipeStream(ctx context.Context) *pipeStream {
	serverCtx, cancel := context.WithCancel(ctx)
	return &pipeStream{
		toServer: make(chan []byte), toClient: make(chan []byte),
		clientCtx: ctx, serverCtx: serverCtx, serverCancel: cancel, handlerDone: make(chan struct{}),
	}
}

type clientEnd struct {
	s   *pipeStream
	tap func(*signalspb.OpenInput)
}

func (c *clientEnd) Header() (metadata.MD, error) { return nil, nil } //nolint:nilnil // The pipe has no headers.
func (c *clientEnd) Trailer() metadata.MD         { return nil }
func (c *clientEnd) CloseSend() error             { return nil }
func (c *clientEnd) Context() context.Context     { return c.s.clientCtx }

func (c *clientEnd) SendMsg(m any) error {
	if in, ok := m.(*signalspb.OpenInput); ok {
		c.s.mu.Lock()
		if clone, cloned := proto.Clone(in).(*signalspb.OpenInput); cloned {
			c.s.sent = append(c.s.sent, clone)
		}
		c.s.mu.Unlock()
		if c.tap != nil {
			c.tap(in)
		}
	}
	message, err := asMessage(m)
	if err != nil {
		return err
	}
	data, err := proto.Marshal(message)
	if err != nil {
		return err
	}
	select {
	case c.s.toServer <- data:
		return nil
	case <-c.s.serverCtx.Done():
		return io.EOF
	case <-c.s.clientCtx.Done():
		return status.FromContextError(c.s.clientCtx.Err()).Err()
	}
}

func (c *clientEnd) RecvMsg(m any) error {
	select {
	case data, ok := <-c.s.toClient:
		if !ok {
			if c.s.handlerErr == nil {
				return io.EOF
			}
			return c.s.handlerErr
		}
		message, err := asMessage(m)
		if err != nil {
			return err
		}
		return proto.Unmarshal(data, message)
	case <-c.s.clientCtx.Done():
		return status.FromContextError(c.s.clientCtx.Err()).Err()
	}
}

var errNotAMessage = errors.New("the pipe carries protobuf messages")

func asMessage(m any) (proto.Message, error) {
	message, ok := m.(proto.Message)
	if !ok {
		return nil, errNotAMessage
	}
	return message, nil
}

type serverEnd struct{ s *pipeStream }

func (e *serverEnd) SetHeader(metadata.MD) error  { return nil }
func (e *serverEnd) SendHeader(metadata.MD) error { return nil }
func (e *serverEnd) SetTrailer(metadata.MD)       {}
func (e *serverEnd) Context() context.Context     { return e.s.serverCtx }

func (e *serverEnd) SendMsg(m any) error {
	message, err := asMessage(m)
	if err != nil {
		return err
	}
	data, err := proto.Marshal(message)
	if err != nil {
		return err
	}
	select {
	case e.s.toClient <- data:
		return nil
	case <-e.s.serverCtx.Done():
		return status.FromContextError(e.s.serverCtx.Err()).Err()
	}
}

func (e *serverEnd) RecvMsg(m any) error {
	select {
	case data := <-e.s.toServer:
		message, err := asMessage(m)
		if err != nil {
			return err
		}
		return proto.Unmarshal(data, message)
	case <-e.s.serverCtx.Done():
		return status.FromContextError(e.s.serverCtx.Err()).Err()
	}
}

func (e *serverEnd) Send(m *signalspb.OpenOutput) error { return e.SendMsg(m) }
func (e *serverEnd) Recv() (*signalspb.OpenInput, error) {
	m := &signalspb.OpenInput{}
	return m, e.RecvMsg(m)
}

// rawSend sends bytes to the server as the host's next message, without the client in between.
func (s *pipeStream) rawSend(t testing.TB, data []byte) {
	t.Helper()
	select {
	case s.toServer <- data:
	case <-s.serverCtx.Done():
	}
}

// receive reads the next message that the plugin sent.
func (s *pipeStream) receive(t testing.TB) (*signalspb.OpenOutput, bool) {
	t.Helper()
	data, ok := <-s.toClient
	if !ok {
		return nil, false
	}
	out := &signalspb.OpenOutput{}
	if err := proto.Unmarshal(data, out); err != nil {
		t.Errorf("the plugin sent a message that does not decode: %v", err)
		return nil, false
	}
	return out, true
}

// rawHost is a host that is only a test: it speaks the stream to a Server (or reads what a Client sends to a script) as
// bytes, with nothing of the SDK's client in between, so that it sends what a broken host would. A goroutine reads
// what the plugin sends into out, so that the plugin's writer never waits for the test.
type rawHost struct {
	s      *pipeStream
	cancel context.CancelFunc
	out    chan *signalspb.OpenOutput
}

func rawStream(t testing.TB, conn *pipeConn) *rawHost {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	end, err := conn.NewStream(ctx, nil, "")
	require.NoError(t, err)
	client, isClient := end.(*clientEnd)
	require.True(t, isClient)
	h := &rawHost{s: client.s, cancel: cancel, out: make(chan *signalspb.OpenOutput, 1<<12)}
	go func() {
		defer close(h.out)
		for {
			out, ok := h.s.receive(t)
			if !ok {
				return
			}
			h.out <- out
		}
	}()
	t.Cleanup(cancel)
	return h
}

func marshalInput(t testing.TB, in *signalspb.OpenInput) []byte {
	t.Helper()
	data, err := proto.Marshal(in)
	require.NoError(t, err)
	return data
}

func protoMarshal(m proto.Message) ([]byte, error) { return proto.Marshal(m) }

func mustMarshal(t testing.TB, m proto.Message) []byte {
	t.Helper()
	data, err := proto.Marshal(m)
	require.NoError(t, err)
	return data
}

func (h *rawHost) rawSend(t testing.TB, data []byte) { h.s.rawSend(t, data) }

func (h *rawHost) sendInput(t testing.TB, in *signalspb.OpenInput) { h.rawSend(t, marshalInput(t, in)) }

// expect returns the next message of the plugin, and fails the test when the stream has ended.
func (h *rawHost) expect(t testing.TB) *signalspb.OpenOutput {
	t.Helper()
	out, ok := <-h.out
	require.True(t, ok, "the stream ended")
	return out
}

// openSession opens a session and returns once the plugin says that it is open, with what it sent before.
//
//nolint:unparam // The tests open their one session as number 1.
func (h *rawHost) openSession(t testing.TB, id uint64, request signals.OpenRequest) {
	t.Helper()
	h.sendInput(t, &signalspb.OpenInput{Session: id, Input: &signalspb.OpenInput_Open{Open: request.ToProto()}})
	for {
		out := h.expect(t)
		if out.GetOpened() != nil {
			return
		}
		require.NotNil(t, out.GetFrame(), "only frames come ahead of opened")
	}
}

func (h *rawHost) ack(t testing.TB, session, seq uint64) {
	t.Helper()
	h.sendInput(t, &signalspb.OpenInput{Session: session, Input: &signalspb.OpenInput_Ack{Ack: &signalspb.Ack{Seq: seq}}})
}

// finish ends the stream as the host does.
func (h *rawHost) finish() { h.cancel() }

// streamProvider is a provider that serves live sessions through the functions that a test sets.
type streamProvider struct {
	*fake
	open func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error)
}

func (p *streamProvider) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	if p.open == nil {
		p.t.Errorf("provider code ran: Open")
		return nil, signals.Unsupported(nil)
	}
	return p.open(ctx, r, sink)
}

// liveSession is a session whose calls are the functions that a test sets.
type liveSession struct {
	update func(context.Context, signals.Selection) (signals.SelectionResult, error)
	list   func(context.Context, signals.SourcesRequest) (signals.SourcePage, error)
	facets func(context.Context, signals.FacetValuesRequest) (signals.FacetValuePage, error)
	closed chan struct{}
	once   sync.Once
}

func newLiveSession() *liveSession { return &liveSession{closed: make(chan struct{})} }

func (s *liveSession) Update(ctx context.Context, sel signals.Selection) (signals.SelectionResult, error) {
	if s.update == nil {
		return signals.SelectionResult{Revision: 1, Limit: 20}, nil
	}
	return s.update(ctx, sel)
}

func (s *liveSession) ListSources(ctx context.Context, r signals.SourcesRequest) (signals.SourcePage, error) {
	if s.list == nil {
		return signals.SourcePage{}, nil
	}
	return s.list(ctx, r)
}

func (s *liveSession) ListFacetValues(
	ctx context.Context, r signals.FacetValuesRequest,
) (signals.FacetValuePage, error) {
	if s.facets == nil {
		return signals.FacetValuePage{}, nil
	}
	return s.facets(ctx, r)
}

func (s *liveSession) Close(context.Context) error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func requireRule(t testing.TB, err error, rule signals.Rule) {
	t.Helper()
	var refusal *signals.Error
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, rule, refusal.Rule, "%v", err)
}

// recorder is the host's sink: it takes what the client delivers. Its Send waits for the test's gate, if the test set
// one, so that a test makes the consumer slow, and its Report waits for the hold.
type recorder struct {
	frames chan signals.Frame
	events chan signals.SessionEvent
	gate   chan struct{}
	hold   chan struct{}
}

func newRecorder() *recorder {
	return &recorder{frames: make(chan signals.Frame, 1<<12), events: make(chan signals.SessionEvent, 1<<12)}
}

func (r *recorder) Next() signals.Stream {
	panic("the client never asks a host's sink for the numbers of a frame")
}

func (r *recorder) Send(ctx context.Context, f signals.Frame) error {
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case r.frames <- f:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *recorder) Report(ctx context.Context, e signals.SessionEvent) error {
	if r.hold != nil {
		select {
		case <-r.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case r.events <- e:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ended returns the end report of the session, which is the last that the sink takes.
func (r *recorder) ended(t testing.TB) signals.SessionEvent {
	t.Helper()
	for e := range r.events {
		if e.Kind == signals.SessionEnded {
			return e
		}
	}
	t.Fatal("no end report")
	return signals.SessionEvent{}
}

// rig is a host's Client on a pipe to a plugin's Server over a provider.
type rig struct {
	conn     *pipeConn
	client   *signalsplugin.Client
	provider *streamProvider
}

func newRig(t testing.TB, open func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error)) *rig {
	t.Helper()
	provider := &streamProvider{fake: neverCalled(t), open: open}
	conn := &pipeConn{server: signalsplugin.NewServer(provider)}
	return &rig{conn: conn, client: signalsplugin.NewClient(conn), provider: provider}
}

func logsRequest(connection string) signals.OpenRequest {
	return signals.OpenRequest{
		Connection: connection,
		Origin:     signals.QuerySubject{PluginID: testPlugin, Subject: podSubject("api-1")},
		Signals:    []string{"logs"},
		Selection:  signals.DefaultSelection(),
		Follow:     true,
	}
}

// logsFrame builds the next stream frame of a session of logs: lines lines of the source numbered n, and when first is
// true the entries of a pod and of that source, which are new to the session.
//
// It runs in the goroutines of providers, so it reports a failure without stopping the goroutine.
//
//nolint:unparam // The sources of the later frames are all the first of the session in these tests.
func logsFrame(t testing.TB, sink signals.Sink, first bool, source uint32, lines int, body string) signals.Frame {
	t.Helper()
	next := sink.Next()
	b := signals.NewLogs(signals.LogsSpec{Stream: &next, Rows: lines})
	if first {
		pod, err := b.AddSubject(testPlugin, podSubject("api-1"))
		if err != nil {
			t.Errorf("adding the subject of a frame: %v", err)
			return signals.Frame{}
		}
		n, err := b.AddSource("api-1/main", pod, true)
		if err != nil {
			t.Errorf("adding the source of a frame: %v", err)
			return signals.Frame{}
		}
		source = n
	}
	for i := range lines {
		b.Line(signals.Line{Source: source, Time: testStart + int64(i), Body: []byte(body + strconv.Itoa(i))})
	}
	frame, err := b.Frame()
	if err != nil {
		t.Errorf("building a frame: %v", err)
	}
	return frame
}

// bodies returns the bodies of the lines of a logs frame.
func bodies(t testing.TB, f signals.Frame) []string {
	t.Helper()
	field := f.Fields[1]
	out := make([]string, f.Rows)
	for i := range out {
		out[i] = string(field.Bytes(i))
	}
	return out
}
