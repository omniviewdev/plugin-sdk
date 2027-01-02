package logs_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/logs"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest/minimal"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

const logsSignal = "svc.logs"

func pod(name string) resourcev2.Subject {
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: name,
			Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
		}},
	}
}

// provider is the smallest provider that is made of a logs.Service: one resolver, one kind. Its rows reads and its
// sessions are the service's, and it has nothing else.
type provider struct {
	svc *logs.Service
	// sources are what the resolver lists for a subject, by its id.
	sources func(subject string) []logs.LogSource
	// texts are what a source reads, by the subject and the source.
	texts func(subject, source string) string
	line  *minimal.LineSource

	mu   sync.Mutex
	gate chan struct{}
}

// Hold makes the provider wait for its source until the returned function is called, as a slow source does.
func (p *provider) Hold() func() {
	gate := make(chan struct{})
	p.mu.Lock()
	p.gate = gate
	p.mu.Unlock()
	return func() { p.mu.Lock(); p.gate = nil; p.mu.Unlock(); close(gate) }
}

// available waits while the provider is held, and says whether it answered before ctx ended.
func (p *provider) available(ctx context.Context) bool {
	p.mu.Lock()
	gate := p.gate
	p.mu.Unlock()
	if gate == nil {
		return true
	}
	select {
	case <-gate:
		return true
	case <-ctx.Done():
		return false
	}
}

var (
	_ signals.Provider = (*provider)(nil)
	_ signals.Streamer = (*provider)(nil)
)

func newProvider(
	t *testing.T, sources func(string) []logs.LogSource, texts func(string, string) string,
) *provider {
	t.Helper()
	p := &provider{sources: sources, texts: texts, line: minimal.NewLineSource()}
	svc, err := logs.NewService(logs.ProviderOptions{
		Resources: map[string]logs.Resource{"core/v1/Pod": {
			Resolve: func(_ context.Context, req logs.ResolveRequest) (*logs.ResolveResult, error) {
				return &logs.ResolveResult{Sources: p.sources(req.Origin.Subject.Reference.Address.ID)}, nil
			},
		}},
		Kinds: map[string]logs.Kind{"pod": {Open: func(_ context.Context, req logs.OpenRequest) (io.ReadCloser, error) {
			if p.texts == nil {
				return p.line.Reader(), nil
			}
			return io.NopCloser(strings.NewReader(p.texts(req.Origin.Subject.Reference.Address.ID, req.Source.ID))), nil
		}}},
	})
	require.NoError(t, err)
	p.svc = svc
	return p
}

func (p *provider) Describe(_ context.Context, r signals.DescribeRequest) (signals.Catalog, error) {
	src := signals.Source{PluginID: "svc", ConnectionID: r.Connection, Native: true}
	pods := signals.Applies{Targets: []signals.Target{{Provider: "kubernetes", Type: "core/v1/Pod"}}}
	return signals.Catalog{Epoch: "1", Descriptors: []signals.Descriptor{
		{ID: "svc.cpu", Kind: signals.KindNumeric, Unit: unit.Cores, Display: "CPU", Applies: pods, Source: src},
		{
			ID: logsSignal, Kind: signals.KindLogs, Display: "Logs", Applies: pods, Source: src,
			Stream: true, SelectsRows: true,
		},
	}}, nil
}

func (p *provider) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	frames := make([]signals.Frame, 0, len(r.Signals))
	if !p.available(ctx) || ctx.Err() != nil { // the source did not answer before the deadline: failed, never a value
		for range r.Signals {
			frames = append(frames, signals.NoData(signals.KindNumeric, signals.StatusFailed, ""))
		}
		return signals.QueryResponse{Frames: frames}, nil
	}
	if r.Window.Rows != nil {
		return p.svc.Query(ctx, r)
	}
	for range r.Signals {
		frames = append(frames, signals.NoData(signals.KindNumeric, signals.StatusUnsupported, ""))
	}
	return signals.QueryResponse{Frames: frames}, nil
}

func (p *provider) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	return p.svc.Open(ctx, r, sink)
}

func goodSource() logs.LogSource {
	return logs.LogSource{ID: "main", Kind: "pod", Label: "container main", Default: true, Instance: "i1"}
}

// hostile are sources that a resolver of a plugin that does not mean harm could still list: text that a viewer must not
// show as it is, and labels that no description of a source may carry.
func hostile() []logs.LogSource {
	return []logs.LogSource{
		{ID: "esc \x1b]52;c;c2VjcmV0\x07", Kind: "pod", Label: "x", Default: true, Instance: "i1"},
		{ID: "bidi", Kind: "pod", Label: "a\u202eb", Default: true, Instance: "i1"},
		{ID: "proto", Kind: "pod", Label: "p", Labels: map[string]string{"__proto__": "x"}, Default: true, Instance: "i1"},
		{ID: "utf8", Kind: "pod", Label: "u", Labels: map[string]string{"k": "\xff"}, Default: true, Instance: "i1"},
	}
}

// The service, run by the kit through the real stream: its session is open before it sends, its frames and reports
// follow the rules of the stream, and what a resolver lists that no description may carry is in no frame, page or
// report.
func TestAServiceKeepsTheContractOfTheStream(t *testing.T) {
	p := newProvider(t, func(string) []logs.LogSource {
		return append(hostile(), goodSource())
	}, nil)
	signalstest.Run(t, p, signalstest.Fixtures{
		Connection: "prod",
		Subjects:   []signals.QuerySubject{{PluginID: "kubernetes", Subject: pod("api-1")}},
		At:         1_795_000_000_000_000,
		Hold:       p.Hold,
		Stream: &signalstest.Stream{
			Request: signals.OpenRequest{
				Connection: "prod", Origin: signals.QuerySubject{PluginID: "kubernetes", Subject: pod("api-1")},
				Signals: []string{logsSignal}, Selection: signals.DefaultSelection(),
			},
			Source: p.line,
		},
	})
	require.Positive(t, p.svc.Dropped(), "what was left out is counted")
}

// A sink that takes nothing, as a host whose transport broke.
type brokenSink struct {
	mu     sync.Mutex
	events []signals.SessionEvent
	over   chan struct{} // closed by the first report of the end
	once   sync.Once
}

func (*brokenSink) Next() signals.Stream { return signals.Stream{Seq: 1} }
func (*brokenSink) Send(context.Context, signals.Frame) error {
	return errors.New("the transport broke")
}

func (s *brokenSink) Report(_ context.Context, ev signals.SessionEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	if ev.Kind == signals.SessionEnded {
		s.once.Do(func() { close(s.over) })
	}
	return nil
}

func (s *brokenSink) ended() []signals.SessionEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []signals.SessionEvent
	for _, ev := range s.events {
		if ev.Kind == signals.SessionEnded {
			out = append(out, ev)
		}
	}
	return out
}

// A session that stops for a reason of its own tells the host that it is over, with a sentence that holds nothing of
// the reason.
func TestAServiceSessionThatFailsReportsItsEnd(t *testing.T) {
	p := newProvider(t, func(string) []logs.LogSource { return []logs.LogSource{goodSource()} }, nil)
	sink := &brokenSink{over: make(chan struct{})}
	req := signals.OpenRequest{
		Connection: "prod", Origin: signals.QuerySubject{PluginID: "kubernetes", Subject: pod("api-1")},
		Signals: []string{logsSignal}, Selection: signals.DefaultSelection(), Follow: true,
	}
	session, err := p.Open(t.Context(), req, sink)
	require.NoError(t, err)
	p.line.Feed("a line")
	<-sink.over // the sink refuses the frame that the line makes; the session ends, and says so
	ended := sink.ended()
	require.Len(t, ended, 1)
	require.Equal(t, signals.EndFailed, ended[0].Cause)
	require.NotContains(t, ended[0].Message, "transport")
	require.NoError(t, session.Close(t.Context()))
}

// Two subjects that both list a source with the id "main" are two sources: the lines of each are about their own.
func TestARowsReadOfTwoSubjectsThatShareASourceIDKeepsEachLineWithItsSubject(t *testing.T) {
	p := newProvider(t,
		func(string) []logs.LogSource { return []logs.LogSource{goodSource()} },
		func(subject, _ string) string {
			return "1970-01-01T00:00:00.000001Z " + subject + " one\n1970-01-01T00:00:00.000003Z " + subject + " three\n"
		})
	req := signals.QueryRequest{
		Connection: "prod", Signals: []string{logsSignal}, Deadline: 5 * time.Second,
		Subjects: []signals.QuerySubject{
			{PluginID: "kubernetes", Subject: pod("api-1")}, {PluginID: "kubernetes", Subject: pod("api-2")},
		},
		Window: signals.ReadWindow{Rows: &signals.RowsRead{Limit: 100, Order: signals.OrderOldestFirst}},
	}
	resp, err := p.Query(t.Context(), req)
	require.NoError(t, err)
	require.NoError(t, resp.Validate())
	f := &resp.Frames[0]
	require.Len(t, f.Meta.Sources, 2)
	require.Len(t, f.Meta.Subjects, 2)
	owner := map[uint32]string{}
	for i := range f.Meta.Sources {
		for j := range f.Meta.Subjects {
			if f.Meta.Subjects[j].N == f.Meta.Sources[i].Subject {
				owner[f.Meta.Sources[i].N] = f.Meta.Subjects[j].Subject.Reference.Address.ID
			}
		}
	}
	var source *signals.Field
	for i := range f.Fields {
		if f.Fields[i].Name == "source" {
			source = &f.Fields[i]
		}
	}
	require.NotNil(t, source)
	require.Equal(t, 4, f.Rows)
	for row := range f.Rows {
		body := string(f.Fields[1].Bytes(row))
		require.True(t, strings.HasPrefix(body, owner[source.Refs[row]]), "%q is about %q", body, owner[source.Refs[row]])
	}
}

// A resolver that lists text that no viewer may show gets none of it in a rows read either: the source that is clean is
// read, and the others are left out, and counted.
func TestARowsReadLeavesOutWhatNoDescriptionMayCarry(t *testing.T) {
	p := newProvider(t,
		func(string) []logs.LogSource { return append(hostile(), goodSource()) },
		func(string, string) string { return "1970-01-01T00:00:00.000001Z hello\n" })
	req := signals.QueryRequest{
		Connection: "prod", Signals: []string{logsSignal}, Deadline: 5 * time.Second,
		Subjects: []signals.QuerySubject{{PluginID: "kubernetes", Subject: pod("api-1")}},
		Window:   signals.ReadWindow{Rows: &signals.RowsRead{Limit: 100, Order: signals.OrderOldestFirst}},
	}
	resp, err := p.Query(t.Context(), req)
	require.NoError(t, err)
	require.NoError(t, resp.Validate())
	require.Len(t, resp.Frames[0].Meta.Sources, 1)
	require.Equal(t, "main", resp.Frames[0].Meta.Sources[0].ID)
}
