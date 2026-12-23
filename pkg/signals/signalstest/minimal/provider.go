// Package minimal is the smallest signals provider that passes signalstest, and the template of the signals part of a
// plugin. It serves from memory, holds no secret and opens no connection: a numeric signal and a series by Query, and
// a live logs signal through pkg/signals/logs, and a live events signal. Copy it, and put your source where the memory
// is.
package minimal

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/logs"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// The id of the plugin, and the ids of its signals.
const (
	PluginID = "minimal"
	Now      = "minimal.cpu_now"
	CPU      = "minimal.cpu"
	Logs     = "minimal.logs"
	Events   = "minimal.events"
)

// Sample is the CPU of a pod at an instant, in microseconds. Missing says that the source has no value for the instant:
// the answer is a status, never a zero.
type Sample struct {
	At      int64
	Value   float64
	Missing bool
}

// Provider is the provider. The fields are its memory, set before it serves.
type Provider struct {
	// CPU is the samples of each pod, by the pod's id, in time order. The numeric signal is the latest.
	CPU map[string][]Sample
	// Lines is what the live logs signal reads.
	Lines *LineSource
	// Happened is what the live events signal reads.
	Happened *EventSource

	mu   sync.Mutex
	gate chan struct{}
}

var (
	_ signals.Provider = (*Provider)(nil)
	_ signals.Streamer = (*Provider)(nil)
)

// New returns a provider with an empty memory.
func New() *Provider {
	return &Provider{CPU: map[string][]Sample{}, Lines: NewLineSource(), Happened: &EventSource{}}
}

// Hold makes the memory wait until the returned function is called, as a slow source does: a read that is held gives up
// when its context ends. signalstest holds a provider with it, past a deadline.
func (p *Provider) Hold() func() {
	gate := make(chan struct{})
	p.mu.Lock()
	p.gate = gate
	p.mu.Unlock()
	return func() { p.mu.Lock(); p.gate = nil; p.mu.Unlock(); close(gate) }
}

// available waits for the memory, which is held while a gate is set, and says whether it answered before ctx ended.
func (p *Provider) available(ctx context.Context) bool {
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

func (p *Provider) Describe(_ context.Context, r signals.DescribeRequest) (signals.Catalog, error) {
	src := signals.Source{PluginID: PluginID, ConnectionID: r.Connection, Native: true}
	pods := signals.Applies{Targets: []signals.Target{{Provider: "kubernetes", Type: "core/v1/Pod"}}}
	return signals.Catalog{Epoch: "1", Descriptors: []signals.Descriptor{
		{ID: Now, Kind: signals.KindNumeric, Unit: unit.Cores, Display: "CPU now", Applies: pods, Source: src},
		{ID: CPU, Kind: signals.KindSeries, Unit: unit.Cores, Display: "CPU", Applies: pods, Source: src},
		{ID: Logs, Kind: signals.KindLogs, Display: "Logs", Applies: pods, Source: src, Stream: true},
		{ID: Events, Kind: signals.KindEvents, Display: "Events", Applies: pods, Source: src, Stream: true},
	}}, nil
}

func (p *Provider) Query(ctx context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
	src := signals.Source{PluginID: PluginID, ConnectionID: r.Connection, Native: true}
	up := p.available(ctx) && ctx.Err() == nil // false when the source did not answer before the deadline
	var frames []signals.Frame
	for _, id := range r.Signals {
		switch {
		case id == Now && r.Window.Current != nil:
			frames = append(frames, p.now(r, src, up))
		case id == CPU && r.Window.Range != nil:
			frames = append(frames, p.series(ctx, r, src, up)...)
		case id == Events && r.Window.Rows != nil: // the events are live only
			frames = append(frames, signals.NoData(signals.KindEvents, signals.StatusUnsupported, ""))
		default: // not a signal of this provider, or not a read of it: unsupported, and never a value
			frames = append(frames, signals.NoData(frameKind(r.Window), signals.StatusUnsupported, ""))
		}
	}
	return signals.QueryResponse{Frames: frames}, nil
}

func frameKind(w signals.ReadWindow) signals.Kind {
	switch {
	case w.Range != nil:
		return signals.KindSeries
	case w.Rows != nil:
		return signals.KindLogs
	}
	return signals.KindNumeric
}

// now answers the latest sample of each pod, or a status for a pod that has none.
func (p *Provider) now(r signals.QueryRequest, src signals.Source, up bool) signals.Frame {
	b := signals.NewNumeric(signals.NumericSpec{Source: src, Signal: Now, Display: "CPU now", Unit: unit.Cores})
	for _, s := range r.Subjects {
		n, _ := b.AddSubject(s.PluginID, s.Subject)
		history := p.CPU[podOf(s)]
		switch {
		case !up: // the source did not answer in time: failed, for this pair
			b.NoValue(n, signals.StatusFailed, 0)
		case len(history) == 0:
			b.NoValue(n, signals.StatusMissing, 0)
		case history[len(history)-1].Missing:
			b.NoValue(n, signals.StatusMissing, history[len(history)-1].At)
		default:
			b.Value(n, history[len(history)-1].Value, history[len(history)-1].At)
		}
	}
	frame, _ := b.Frame()
	return frame
}

// series answers the samples of each pod in the window: on its grid when it has a step, and as they are when it has
// none. Both loops are bounded by the request and look at ctx at each step.
func (p *Provider) series(ctx context.Context, r signals.QueryRequest, src signals.Source, up bool) []signals.Frame {
	failed := []signals.Frame{signals.NoData(signals.KindSeries, signals.StatusFailed, "")}
	if !up {
		return failed
	}
	w := r.Window.Range
	var frames []signals.Frame
	for _, s := range r.Subjects {
		history := p.CPU[podOf(s)]
		spec := signals.SeriesSpec{Source: src, Signal: CPU, Display: "CPU", Unit: unit.Cores}
		if len(history) > 0 {
			spec.ObservedAt = history[len(history)-1].At
		}
		var frame signals.Frame
		var err error
		if w.Step > 0 {
			frame, err = grid(ctx, spec, s, history, w)
		} else {
			frame, err = raw(ctx, spec, s, history, w)
		}
		if err != nil { // the context ended, or the source could not make a frame
			return failed
		}
		frames = append(frames, frame)
	}
	return frames
}

// grid answers a slot for each step of the window, with a gap where the source has no sample. A valid window holds at
// most MaxPoints slots.
func grid(
	ctx context.Context, spec signals.SeriesSpec, s signals.QuerySubject, history []Sample, w *signals.Window,
) (signals.Frame, error) {
	b := signals.NewGridSeries(spec, signals.Grid{From: w.From, Step: w.Step})
	_, _ = b.AddSubject(s.PluginID, s.Subject)
	for at, n := w.From, 0; at <= w.To && n < signals.MaxPoints; at, n = at+w.Step, n+1 {
		if err := ctx.Err(); err != nil {
			return signals.Frame{}, err
		}
		if sample, ok := sampleAt(history, at); ok && !sample.Missing {
			b.Point(sample.Value)
		} else {
			b.Gap()
		}
	}
	return b.Frame()
}

// raw answers the samples of the window as the source holds them, a point for each and a gap for each that is missing.
func raw(
	ctx context.Context, spec signals.SeriesSpec, s signals.QuerySubject, history []Sample, w *signals.Window,
) (signals.Frame, error) {
	b := signals.NewSeries(spec)
	b.Window(w.From, w.To)
	_, _ = b.AddSubject(s.PluginID, s.Subject)
	for i := 0; i < len(history) && i < signals.MaxPoints; i++ {
		if err := ctx.Err(); err != nil {
			return signals.Frame{}, err
		}
		switch sample := history[i]; {
		case sample.At < w.From || sample.At > w.To:
		case sample.Missing:
			b.Gap(sample.At)
		default:
			b.Point(sample.At, sample.Value)
		}
	}
	return b.Frame()
}

// podOf is the id of the pod that a subject names, and empty for a subject that names no resource.
func podOf(s signals.QuerySubject) string {
	if ref := s.Subject.Reference; ref != nil {
		return ref.Address.ID
	}
	return ""
}

func sampleAt(history []Sample, at int64) (Sample, bool) {
	for _, s := range history {
		if s.At == at {
			return s, true
		}
	}
	return Sample{}, false
}

// Open starts a session of the signal that the request names: of the lines of the memory's log, from its start until
// the log ends, or of its events.
func (p *Provider) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &session{cancel: cancel, done: make(chan struct{})}
	if r.Signals[0] == Events {
		go s.runEvents(ctx, r, sink, p.Happened)
	} else {
		go s.run(ctx, r, sink, p.Lines.Reader())
	}
	return s, nil
}

type session struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// run reads the log into batches of lines, and sends each batch as a frame: the frame introduces the pod and the source
// once, in its first line's batch, and the sink numbers the frames and holds them to the credit that the host gives.
func (s *session) run(ctx context.Context, r signals.OpenRequest, sink signals.Sink, lines io.ReadCloser) {
	defer close(s.done)
	var (
		batcher = logs.Batcher{Source: signals.Source{PluginID: PluginID, ConnectionID: r.Connection, Native: true}}
		numbers logs.Numbering
		intro   = &logs.Introduction{
			Source: 1, ID: "main", TimesAreSource: true, Subject: 1,
			NewSubject: &logs.NewSubject{PluginID: r.Origin.PluginID, Subject: r.Origin.Subject},
		}
	)
	err := logs.ReadSource(ctx, lines, logs.Options{}, func(ctx context.Context, c *logs.Chunk) error {
		batches := batcher.AddChunk(c, 1, signals.OriginCurrent, intro, time.Now())
		intro = nil
		if last, ok := batcher.Take(); ok {
			batches = append(batches, last)
		}
		for _, batch := range batches {
			frame, err := batch.Frame(sink.Next(), &numbers)
			if err == nil {
				err = sink.Send(ctx, frame)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if ctx.Err() == nil { // the session ends itself: the log ended, or the source failed
		cause := signals.EndCompleted
		if err != nil {
			cause = signals.EndFailed
		}
		_ = sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionEnded, Cause: cause})
	}
}

func (s *session) Update(_ context.Context, sel signals.Selection) (signals.SelectionResult, error) {
	limit := sel.AppliedLimit(signals.DefaultSourceLimit, signals.MaxSourceLimitCeiling)
	return signals.SelectionResult{Revision: 1, Limit: limit}, nil
}

func (s *session) ListSources(context.Context, signals.SourcesRequest) (signals.SourcePage, error) {
	return signals.SourcePage{}, signals.Unsupported(nil)
}

func (s *session) ListFacetValues(context.Context, signals.FacetValuesRequest) (signals.FacetValuePage, error) {
	return signals.FacetValuePage{}, signals.Unsupported(nil)
}

// Close stops the session and waits for it to stop, or for ctx to end.
func (s *session) Close(ctx context.Context) error {
	s.cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
