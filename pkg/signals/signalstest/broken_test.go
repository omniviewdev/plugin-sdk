package signalstest_test

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest/minimal"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// base is the minimal provider, which each broken provider below breaks in one way.
type base struct{ *minimal.Provider }

func okCode() uint16 { return uint16(signals.StatusOK.Code()) }

// setBit marks row i of a column as having a value.
func setBit(valid []byte, i int) {
	if valid != nil {
		valid[i/8] |= 1 << (i % 8)
	}
}

// numeric calls edit on each numeric frame that has data.
func edited(
	resp signals.QueryResponse, err error, kind signals.Kind, edit func(*signals.Frame),
) (signals.QueryResponse, error) {
	for i := range resp.Frames {
		if f := &resp.Frames[i]; f.Meta.Kind == kind && f.Meta.Status == signals.StatusOK {
			edit(f)
		}
	}
	return resp, err
}

// zeroForNumericGap answers a subject that the source has no value for with a zero, and the status ok.
type zeroForNumericGap struct{ base }

func (p zeroForNumericGap) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	resp, err := p.base.Query(ctx, r)
	return edited(resp, err, signals.KindNumeric, func(f *signals.Frame) {
		value, status := &f.Fields[1], &f.Fields[2]
		for i := range status.Codes {
			if status.Codes[i] != okCode() {
				status.Codes[i], value.Numbers[i] = okCode(), 0
				setBit(value.Valid, i)
			}
		}
	})
}

// zeroForSeriesGap answers a point that the source has no value for with a zero.
type zeroForSeriesGap struct{ base }

func (p zeroForSeriesGap) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	resp, err := p.base.Query(ctx, r)
	return edited(resp, err, signals.KindSeries, func(f *signals.Frame) {
		value := &f.Fields[1]
		for i := range value.Numbers {
			value.Numbers[i] = 0
			setBit(value.Valid, i)
		}
	})
}

// stampsTheCall gives every value the instant of the call as the time that it was observed.
type stampsTheCall struct{ base }

func (p stampsTheCall) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	resp, err := p.base.Query(ctx, r)
	return edited(resp, err, signals.KindNumeric, func(f *signals.Frame) {
		observed := &f.Fields[3]
		for i := range observed.Times {
			observed.Times[i] = r.Window.Current.At
			setBit(observed.Valid, i)
		}
	})
}

// skipsAPair answers the first subject only.
type skipsAPair struct{ base }

func (p skipsAPair) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	r.Subjects = r.Subjects[:1]
	return p.base.Query(ctx, r)
}

// answersUndescribed gives a value to every signal that it was asked for, whether it described it or not.
type answersUndescribed struct{ base }

func (p answersUndescribed) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	resp, err := p.base.Query(ctx, r)
	for _, id := range r.Signals {
		if id == minimal.Now || id == minimal.CPU || id == minimal.Logs || r.Window.Current == nil {
			continue
		}
		b := signals.NewNumeric(signals.NumericSpec{
			Source: signals.Source{PluginID: minimal.PluginID, ConnectionID: r.Connection, Native: true},
			Signal: id, Unit: unit.Count,
		})
		for _, s := range r.Subjects {
			n, _ := b.AddSubject(s.PluginID, s.Subject)
			b.Value(n, 1, at-step)
		}
		frame, _ := b.Frame()
		resp.Frames = append(resp.Frames, frame)
	}
	return resp, err
}

// changingLabels labels each series differently every time it is read.
type changingLabels struct {
	base
	reads atomic.Int64
}

func (p *changingLabels) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	resp, err := p.base.Query(ctx, r)
	n := strconv.FormatInt(p.reads.Add(1), 10)
	return edited(resp, err, signals.KindSeries, func(f *signals.Frame) {
		f.Fields[1].Labels = []signals.Label{{Key: "read", Value: n}}
	})
}

// ignoresTheDeadline waits for its source with no regard for the context of the call.
type ignoresTheDeadline struct {
	base
	gate chan struct{}
}

func (p *ignoresTheDeadline) Hold() func() {
	p.gate = make(chan struct{})
	gate := p.gate
	return func() { close(gate) }
}

func (p *ignoresTheDeadline) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	if p.gate != nil {
		<-p.gate
	}
	return p.base.Query(ctx, r)
}

// failsQuery is a provider whose Query fails with an error that holds a text of its own.
type failsQuery struct {
	base
	err error
}

func (p failsQuery) Query(context.Context, signals.QueryRequest) (signals.QueryResponse, error) {
	return signals.QueryResponse{}, p.err
}

// failsDescribe is a provider whose Describe fails.
type failsDescribe struct{ base }

func (failsDescribe) Describe(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
	return signals.Catalog{}, signals.Unavailable(nil)
}

// editsCatalog changes the catalog that the minimal provider describes.
type editsCatalog struct {
	base
	edit func(*signals.Catalog)
}

func (p editsCatalog) Describe(ctx context.Context, r signals.DescribeRequest) (signals.Catalog, error) {
	c, err := p.base.Describe(ctx, r)
	p.edit(&c)
	return c, err
}

// answersRows answers a read of rows with the frame that make builds.
type answersRows struct {
	base
	make func(r signals.QueryRequest) signals.Frame
}

func (p answersRows) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	if r.Window.Rows != nil {
		return signals.QueryResponse{Frames: []signals.Frame{p.make(r)}}, nil
	}
	return p.base.Query(ctx, r)
}

// rowsFrame is a frame of a read of logs with a line at each of the times, in the order given, whose bodies are body.
func rowsFrame(body string, times ...int64) signals.Frame {
	b := signals.NewLogs(signals.LogsSpec{
		Source: signals.Source{PluginID: minimal.PluginID, ConnectionID: "prod", Native: true}, Rows: len(times),
	})
	n, _ := b.AddSubject("kubernetes", pod("api-1"))
	s, _ := b.AddSource("main", n, true)
	for _, t := range times {
		b.Line(signals.Line{Source: s, Time: t, Body: []byte(body)})
	}
	f, _ := b.Frame()
	return f
}

// ascending is a read of rows that answers oldest first, whichever order was asked for.
func ascending(signals.QueryRequest) signals.Frame {
	return rowsFrame("line", at-3*step, at-2*step, at-step)
}

// overTheLimit is a read of rows that holds more lines than were asked for.
func overTheLimit(r signals.QueryRequest) signals.Frame {
	times := make([]int64, r.Window.Rows.Limit+1)
	for i := range times {
		times[i] = at - int64(i)*step
	}
	return rowsFrame("line", times...)
}

// escapeInBody is a read of rows with a line whose body holds a title escape, which the body rule refuses.
func escapeInBody(signals.QueryRequest) signals.Frame {
	f := rowsFrame("0123456789", at-step)
	copy(f.Fields[1].Blob, "\x1b]0;x\x07abcde")
	return f
}

// descendingSeries answers a series whose times fall.
type descendingSeries struct{ base }

func (p descendingSeries) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	resp, err := p.base.Query(ctx, r)
	for i := range resp.Frames {
		if resp.Frames[i].Meta.Kind != signals.KindSeries || resp.Frames[i].Meta.Status != signals.StatusOK {
			continue
		}
		b := signals.NewSeries(signals.SeriesSpec{
			Source: signals.Source{PluginID: minimal.PluginID, ConnectionID: r.Connection, Native: true},
			Signal: minimal.CPU, Unit: unit.Cores,
		})
		_, _ = b.AddSubject(r.Subjects[0].PluginID, r.Subjects[0].Subject)
		b.Point(at-3*step, 1)
		b.Point(at-2*step, 2)
		frame, _ := b.Frame()
		frame.Fields[0].Times[0], frame.Fields[0].Times[1] = frame.Fields[0].Times[1], frame.Fields[0].Times[0]
		resp.Frames[i] = frame
	}
	return resp, err
}

// A streamer that is not the minimal one: it sends what its frames function makes, from a goroutine of its own.
type streams struct {
	base
	run func(ctx context.Context, r signals.OpenRequest, sink signals.Sink)
}

func (p streams) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx, r, sink)
	}()
	return &session{cancel: cancel, done: done}, nil
}

type session struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *session) Update(context.Context, signals.Selection) (signals.SelectionResult, error) {
	return signals.SelectionResult{Revision: 1, Limit: 1}, nil
}

func (s *session) ListSources(context.Context, signals.SourcesRequest) (signals.SourcePage, error) {
	return signals.SourcePage{}, signals.Unsupported(nil)
}

func (s *session) ListFacetValues(context.Context, signals.FacetValuesRequest) (signals.FacetValuePage, error) {
	return signals.FacetValuePage{}, signals.Unsupported(nil)
}

func (s *session) Close(ctx context.Context) error {
	s.cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// lineFrame is a stream frame of one line that introduces the pod and its source, numbered as next says.
func lineFrame(next signals.Stream, body string) signals.Frame {
	b := signals.NewLogs(signals.LogsSpec{
		Source: signals.Source{PluginID: minimal.PluginID, ConnectionID: "prod", Native: true}, Stream: &next, Rows: 1,
	})
	n, _ := b.AddSubject("kubernetes", pod("api-1"))
	s, _ := b.AddSource("main", n, true)
	b.Line(signals.Line{Source: s, Time: at, Body: []byte(body)})
	f, _ := b.Frame()
	return f
}

func ended(ctx context.Context, sink signals.Sink) {
	_ = sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndCompleted})
}

// repeatsAnEntry sends the entries of its subject and its source again in its second frame, with the numbers that it
// sent them under.
func repeatsAnEntry(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) {
	_ = sink.Send(ctx, lineFrame(sink.Next(), "one"))
	again := sink.Next()
	again.FirstSubject, again.FirstSource = 0, 0
	_ = sink.Send(ctx, lineFrame(again, "two"))
	ended(ctx, sink)
}

// repeatsASequenceNumber numbers its second frame as its first.
func repeatsASequenceNumber(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) {
	_ = sink.Send(ctx, lineFrame(sink.Next(), "one"))
	again := sink.Next()
	again.Seq = 1
	_ = sink.Send(ctx, lineFrame(again, "two"))
	ended(ctx, sink)
}

// sendsAnEscape sends a line whose body holds a title escape.
func sendsAnEscape(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) {
	f := lineFrame(sink.Next(), "0123456789")
	copy(f.Fields[1].Blob, "\x1b]0;x\x07abcde")
	_ = sink.Send(ctx, f)
	ended(ctx, sink)
}

// sendsMoreThanItsFirstCredit sends frames from Open itself, before it returns, until it has sent more than the
// credit that a session starts with.
func sendsMoreThanItsFirstCredit(sink signals.Sink) {
	body := strings.Repeat("x", 512<<10)
	for range 12 {
		if sink.Send(context.Background(), lineFrame(sink.Next(), body)) != nil {
			return
		}
	}
}

// preOpen sends from Open, before it returns.
type preOpen struct{ base }

func (p preOpen) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	sendsMoreThanItsFirstCredit(sink)
	return p.base.Open(ctx, r, sink)
}

// dropsWhenOutOfCredit sends its lines through a sink that gives up on a frame when it would have to wait for credit.
type dropsWhenOutOfCredit struct{ base }

func (p dropsWhenOutOfCredit) Open(
	ctx context.Context, r signals.OpenRequest, sink signals.Sink,
) (signals.Session, error) {
	return p.base.Open(ctx, r, lossy{sink})
}

type lossy struct{ signals.Sink }

func (l lossy) Send(ctx context.Context, f signals.Frame) error {
	impatient, cancel := context.WithCancel(ctx)
	cancel()
	_ = l.Sink.Send(impatient, f)
	return nil
}

// neverEnds reads its source to the end and says nothing of it.
type neverEnds struct{ base }

func (p neverEnds) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	return p.base.Open(ctx, r, quiet{sink})
}

type quiet struct{ signals.Sink }

func (quiet) Report(context.Context, signals.SessionEvent) error { return nil }

// ignoresClose returns from Close only when the context that it is given ends.
type ignoresClose struct{ base }

func (p ignoresClose) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	inner, err := p.base.Open(ctx, r, sink)
	return stubborn{inner}, err
}

type stubborn struct{ signals.Session }

func (stubborn) Close(ctx context.Context) error {
	<-ctx.Done()
	return context.Cause(ctx)
}

// notAStreamer describes a signal that it streams, and has no Open.
type notAStreamer struct{ signals.Provider }
