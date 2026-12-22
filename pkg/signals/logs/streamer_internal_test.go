package logs

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// streamRig is a provider that is made of a resolver and a kind, and a session that is open on it, in a bubble, with a
// clock and a sink that a test drives.
type streamRig struct {
	t       *testing.T
	l       *Service
	clock   *fakeClock
	sink    *recordSink
	session signals.Session
	cancel  context.CancelCauseFunc

	mu      sync.Mutex
	listed  []LogSource
	events  chan SourceEvent
	openers map[string]*opener
	resolve func(ctx context.Context, req ResolveRequest) (*ResolveResult, error)
}

func (r *streamRig) opener(id string) *opener {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.openers[id] == nil {
		r.openers[id] = &opener{}
	}
	return r.openers[id]
}

func (r *streamRig) open(ctx context.Context, req OpenRequest) (io.ReadCloser, error) {
	return r.opener(req.Source.ID).open(ctx, StreamRequest{
		Ref: req.Ref, ID: req.Source.ID, Follow: req.Follow, TailLines: req.TailLines, SinceTime: req.SinceTime,
		Resume: req.Resume,
	})
}

func podOrigin() signals.QuerySubject {
	return signals.QuerySubject{PluginID: "p", Subject: podSubject("web")}
}

func openRequest() signals.OpenRequest {
	return signals.OpenRequest{
		Connection: "prod", Origin: podOrigin(), Signals: []string{"pod.logs"}, Selection: signals.DefaultSelection(),
		Follow: true,
	}
}

// newStreamRig opens a session on the sources. It is called in a bubble.
func newStreamRig(t *testing.T, sources []LogSource, mutate ...func(*signals.OpenRequest)) *streamRig {
	t.Helper()
	r := buildRig(t, sources)
	r.start(mutate...)
	return r
}

// buildRig makes the provider, and leaves the session to start, so that a test can set up the sources first.
func buildRig(t *testing.T, sources []LogSource) *streamRig {
	t.Helper()
	r := &streamRig{
		t: t, clock: newFakeClock(), sink: newSink(t), listed: sources, events: make(chan SourceEvent),
		openers: map[string]*opener{},
	}
	r.resolve = func(_ context.Context, req ResolveRequest) (*ResolveResult, error) {
		res := &ResolveResult{Sources: r.listed}
		if req.Watch {
			res.Events = r.events
		}
		return res, nil
	}
	l, err := NewService(ProviderOptions{
		Resources: map[string]Resource{"core/v1/Pod": {
			Resolve:    func(ctx context.Context, req ResolveRequest) (*ResolveResult, error) { return r.resolve(ctx, req) },
			Dimensions: podDims,
		}},
		Kinds: map[string]Kind{"pod": {Open: r.open}},
		Clock: r.clock,
	})
	require.NoError(t, err)
	r.l = l
	return r
}

func (r *streamRig) start(mutate ...func(*signals.OpenRequest)) {
	r.t.Helper()
	req := openRequest()
	for _, m := range mutate {
		m(&req)
	}
	require.NoError(r.t, req.Validate())
	ctx, cancel := context.WithCancelCause(r.t.Context())
	r.cancel = cancel
	var err error
	r.session, err = r.l.Open(ctx, req, r.sink)
	require.NoError(r.t, err)
	synctest.Wait()
}

func pod(id string, labels map[string]string) LogSource {
	return LogSource{ID: id, Kind: "pod", Label: "pod " + id, Labels: labels, Default: true, Instance: "i1"}
}

func (r *streamRig) flush() {
	r.t.Helper()
	r.clock.Advance(signals.BatchDelay)
	synctest.Wait()
}

func (r *streamRig) event(ev SourceEvent) {
	r.t.Helper()
	r.events <- ev
	synctest.Wait()
}

func (r *streamRig) states(id string) []signals.SourceState { return dedupe(r.sink.states(id)) }

func (r *streamRig) close() {
	r.t.Helper()
	require.NoError(r.t, r.session.Close(r.t.Context()))
}

func TestASessionStreamsTheSelectedSourcesAndReportsThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil), pod("b", nil)})
		require.Equal(t, 1, r.opener("a").opens())
		require.Equal(t, 1, r.opener("b").opens())
		r.opener("a").stream(0).write(ts(1, "from a"))
		r.opener("b").stream(0).write(ts(2, "from b"))
		synctest.Wait()
		r.flush()
		require.ElementsMatch(t, []string{"from a", "from b"}, r.sink.bodies())
		subjects, sources := r.sink.tableEntries()
		require.Equal(t, 1, subjects, "the origin is one subject of the session")
		require.Equal(t, 2, sources)
		require.Equal(t, []signals.SourceState{signals.StateConnecting, signals.StateStreaming}, r.states("a"))
		require.Equal(t, 1, r.sink.kinds(signals.SessionReady))
		sums := r.sink.summaries()
		require.NotEmpty(t, sums)
		require.Equal(t, 2, *sums[len(sums)-1].Total)
		require.Equal(t, 2, sums[len(sums)-1].Streaming)
		r.close()
	})
}

func TestASourceThatWritesNothingHasNoEntry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("quiet", nil), pod("loud", nil)})
		r.opener("loud").stream(0).write(ts(1, "x"))
		synctest.Wait()
		r.flush()
		require.Zero(t, r.sink.kinds(signals.SessionRetired))
		subjects, sources := r.sink.tableEntries()
		require.Equal(t, 1, sources, "the source that wrote nothing has no entry in the table")
		require.Equal(t, 1, subjects)
		r.close()
	})
}

func TestABadLabelDropsThatSourceOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tooMany := map[string]string{}
		for i := range signals.MaxLabels + 1 {
			tooMany["k"+strconv.Itoa(i)] = "v"
		}
		bad := []LogSource{
			pod("many", tooMany),
			pod("long value", map[string]string{"k": strings.Repeat("v", signals.MaxSourceLabelValueBytes+1)}),
			pod("utf8", map[string]string{"k": "\xff"}),
			pod("escape \x1b[8m", nil),
			pod("bidi", map[string]string{"k": "a\u202eb"}),
			pod("", nil),
			pod("prototype", map[string]string{"__proto__": "x"}), // a key that the report of a source refuses
		}
		r := newStreamRig(t, append(bad, pod("good", nil)))
		r.opener("good").stream(0).write(ts(1, "x"))
		synctest.Wait()
		r.flush()
		page, err := r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.NoError(t, err)
		require.Equal(t, []string{"good"}, ids(page), "the others are in no page")
		require.Equal(t, int64(len(bad)), r.l.Dropped(), "and every one of them was counted")
		require.Equal(t, []string{"x"}, r.sink.bodies())
		r.close()
	})
}

// leftOut is the dropped count of the latest summary of the session, once the interval of the summaries has passed.
func (r *streamRig) leftOut() int {
	r.t.Helper()
	r.clock.Advance(SummaryInterval)
	synctest.Wait()
	sums := r.sink.summaries()
	require.NotEmpty(r.t, sums)
	last := sums[len(sums)-1]
	require.NotNil(r.t, last.Dropped)
	return *last.Dropped
}

// The dropped count is of the sources that the resolver named and the catalog of the session does not hold, as they are
// now: a source is counted once, however often it is named, and not once it is admitted or gone.
func TestTheSummaryCountsTheSourcesThatTheSessionLeftOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unfit := map[string]string{"__proto__": "x"}
		r := newStreamRig(t, []LogSource{pod("bad", unfit), pod("good", nil)})
		require.Equal(t, 1, r.leftOut())
		r.event(SourceEvent{Type: SourceUpdated, Source: pod("bad", unfit)})
		require.Equal(t, 1, r.leftOut(), "one source, named twice")
		r.event(SourceEvent{Type: SourceAdded, Source: pod("worse \x1b", nil)})
		require.Equal(t, 2, r.leftOut())
		r.event(SourceEvent{Type: SourceUpdated, Source: pod("good", unfit)})
		require.Equal(t, 2, r.leftOut(), "a bad description of a source that the catalog holds leaves it there")
		r.event(SourceEvent{Type: SourceUpdated, Source: pod("bad", nil)})
		require.Equal(t, 1, r.leftOut(), "a source that was repaired is in the catalog")
		r.event(SourceEvent{Type: SourceRemoved, Source: pod("worse \x1b", nil)})
		require.Zero(t, r.leftOut(), "a source that is gone is no longer left out")
		r.close()
	})
}

// An id over its bound is a source of its own, whatever it begins with: neither another such id nor the id that is its
// beginning is the same source.
func TestIDsOverTheirBoundAreCountedApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prefix := strings.Repeat("i", signals.MaxSourceIDBytes)
		named := func(id string) LogSource {
			s := pod("x", nil)
			s.ID = id
			return s
		}
		r := newStreamRig(t, []LogSource{named(prefix + "a"), named(prefix + "b")})
		require.Equal(t, 2, r.leftOut())
		r.event(SourceEvent{Type: SourceAdded, Source: named(prefix)})
		require.Equal(t, 2, r.leftOut(), "admitting the source that their ids begin with admits neither")
		r.event(SourceEvent{Type: SourceRemoved, Source: named(prefix)})
		require.Equal(t, 2, r.leftOut(), "nor does removing it")
		r.event(SourceEvent{Type: SourceRemoved, Source: named(prefix + "a")})
		require.Equal(t, 1, r.leftOut())
		r.close()
	})
}

// A session that has more sources to tell apart than it tracks can no longer say how many are left out: the count is
// absent from then on, and never a number that the sources it forgot are missing from.
func TestACountThatCannotBeKeptIsNotKnownFromThenOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unfit := make([]LogSource, maxExamined)
		for i := range unfit {
			unfit[i] = pod("\x1b"+strconv.Itoa(i), nil)
		}
		r := newStreamRig(t, unfit)
		require.Equal(t, maxExamined, r.leftOut(), "as many as are tracked are still a count")

		dropped := func() *int {
			t.Helper()
			r.clock.Advance(SummaryInterval)
			synctest.Wait()
			sums := r.sink.summaries()
			require.NotEmpty(t, sums)
			return sums[len(sums)-1].Dropped
		}
		r.event(SourceEvent{Type: SourceAdded, Source: unfit[0]})
		require.NotNil(t, dropped(), "a source that is tracked already needs no room")
		r.event(SourceEvent{Type: SourceAdded, Source: pod("\x1bone more", nil)})
		require.Nil(t, dropped())
		r.event(SourceEvent{Type: SourceRemoved, Source: unfit[0]})
		require.Nil(t, dropped(), "room again does not bring the count back")
		r.close()
	})
}

// The count is the session's own, where Service.Dropped adds up every session and every read of rows.
func TestADroppedCountIsOfItsSessionAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a\x1b", nil)})
		require.Equal(t, 1, r.leftOut())

		r.listed = []LogSource{pod("b\x1b", nil), pod("c\x1b", nil)}
		second := newSink(t)
		ses, err := r.l.Open(t.Context(), openRequest(), second)
		require.NoError(t, err)
		synctest.Wait()

		// Nothing that this read lists can be read, so it answers at once.
		r.listed = []LogSource{pod("d\x1b", nil)}
		_, err = r.l.Query(t.Context(), subjectsQuery(10, "", "web"))
		require.NoError(t, err)
		require.Equal(t, int64(4), r.l.Dropped(), "the service adds up both sessions and the row read")

		// A change of the catalog of each brings its next summary.
		r.event(SourceEvent{Type: SourceRemoved, Source: pod("nobody", nil)})
		require.Equal(t, 1, r.leftOut())
		others := second.summaries()
		require.NotEmpty(t, others)
		require.Equal(t, 2, *others[len(others)-1].Dropped)
		require.NoError(t, ses.Close(t.Context()))
		r.close()
	})
}

func TestUpdateReplacesTheSelectionAndLimitAndNeverReachesWhatTheCatalogDoesNotList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil), pod("b", nil)})
		res, err := r.session.Update(t.Context(), signals.Selection{
			Rules: []signals.SourceRule{{Text: "pod b"}}, Include: []string{"ghost"},
		})
		require.NoError(t, err)
		synctest.Wait()
		require.Equal(t, signals.DefaultSourceLimit, res.Limit)
		require.NoError(t, res.Validate())
		select {
		case <-r.opener("a").stream(0).closed:
		default:
			t.Fatal("a source that the selection no longer covers keeps its stream")
		}
		require.Equal(t, 1, r.opener("b").opens())
		r.mu.Lock()
		_, asked := r.openers["ghost"]
		r.mu.Unlock()
		require.False(t, asked, "a source that the catalog does not list was never opened")

		again, err := r.session.Update(t.Context(), signals.Selection{})
		require.NoError(t, err)
		synctest.Wait()
		require.Greater(t, again.Revision, res.Revision)
		select {
		case <-r.opener("b").stream(0).closed:
		default:
			t.Fatal("the zero selection selects nothing")
		}

		limited, err := r.session.Update(t.Context(), signals.Selection{Limit: 1, Rules: []signals.SourceRule{{}}})
		require.NoError(t, err)
		require.Equal(t, 1, limited.Limit)
		synctest.Wait()
		waiting := signals.SourcesRequest{States: []signals.SourceState{signals.StateWaiting}}
		page, err := r.session.ListSources(t.Context(), waiting)
		require.NoError(t, err)
		require.Len(t, page.Sources, 1, "one streams and one waits for the limit")
		require.Equal(t, signals.WaitingLimit, page.Sources[0].WaitingReason)
		r.close()
	})
}

func TestUpdateRefusesASelectionBeyondItsCapsWithoutEchoingIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		refs := make([]string, signals.MaxSelectionRefs+1)
		for i := range refs {
			refs[i] = "secret-" + strconv.Itoa(i)
		}
		_, err := r.session.Update(t.Context(), signals.Selection{Include: refs})
		var coded *signals.Error
		require.ErrorAs(t, err, &coded)
		require.Equal(t, signals.RuleRequest, coded.Rule)
		require.NotContains(t, err.Error(), "secret")
		require.Equal(t, 1, r.opener("a").opens(), "the session is as it was")
		r.close()
	})
}

func TestANewMatchingSourceJoinsWhileFollowingAndAFixedSelectionStaysFixed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		r.event(SourceEvent{Type: SourceAdded, Source: pod("b", nil)})
		require.Equal(t, 1, r.opener("b").opens(), "a source that the rule keeps joins")
		_, err := r.session.Update(t.Context(), signals.Selection{Include: []string{"a"}})
		require.NoError(t, err)
		r.event(SourceEvent{Type: SourceAdded, Source: pod("c", nil)})
		r.mu.Lock()
		_, opened := r.openers["c"]
		r.mu.Unlock()
		require.False(t, opened, "a selection with no rule is fixed")
		r.event(SourceEvent{Type: SourceUpdated, Source: pod("z", nil)})
		require.Equal(t, 0, r.opener("z").opens(), "an update of an unknown source is an add, and the selection is fixed")
		page, err := r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.NoError(t, err)
		require.Len(t, page.Sources, 4)
		r.close()
	})
}

func TestAPinForASourceThatIsNotInTheCatalogYetTakesEffectWhenItJoins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		_, err := r.session.Update(t.Context(), signals.Selection{Include: []string{"late"}})
		require.NoError(t, err)
		r.event(SourceEvent{Type: SourceAdded, Source: pod("late", nil)})
		require.Equal(t, 1, r.opener("late").opens())
		page, err := r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.NoError(t, err)
		for _, s := range page.Sources {
			if s.ID == "late" {
				require.True(t, s.Pinned)
			}
		}
		r.close()
	})
}

func TestARemovedSourceIsKeptInTheCatalogAndTheLinesComeBeforeTheLineThatSaysItWasRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil), pod("b", nil)})
		r.opener("a").stream(0).write(ts(1, "last line of a"))
		synctest.Wait()
		r.event(SourceEvent{Type: SourceRemoved, Source: pod("a", nil), Reason: "the pod was deleted"})
		r.flush()
		require.Equal(t, []string{"last line of a", "removed: the pod was deleted"}, r.sink.bodies())
		page, err := r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.NoError(t, err)
		require.Equal(t, []string{"b"}, ids(page), "a removed source is listed only when its state is asked")
		removed := signals.SourcesRequest{States: []signals.SourceState{signals.StateRemoved}}
		page, err = r.session.ListSources(t.Context(), removed)
		require.NoError(t, err)
		require.Equal(t, []string{"a"}, ids(page))
		require.Equal(t, signals.StateRemoved, r.sink.lastState("a"))

		r.event(SourceEvent{Type: SourceAdded, Source: pod("a", nil)})
		require.Equal(t, 2, r.opener("a").opens(), "it comes back when it is added again")
		page, err = r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.NoError(t, err)
		require.Equal(t, []string{"a", "b"}, ids(page))
		r.close()
	})
}

func (s *recordSink) lastState(id string) signals.SourceState {
	states := s.states(id)
	if len(states) == 0 {
		return ""
	}
	return states[len(states)-1]
}

func TestTheCatalogKeepsAThousandRemovedSourcesAndEveryPinnedOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pinned := []string{"gone-0", "gone-1", "gone-2"}
		r := newStreamRig(t, nil, func(req *signals.OpenRequest) { req.Selection = signals.Selection{Include: pinned} })
		const total = MaxRemovedSources + 500
		for i := range total {
			s := pod("gone-"+strconv.Itoa(i), nil)
			r.event(SourceEvent{Type: SourceAdded, Source: s})
			r.event(SourceEvent{Type: SourceRemoved, Source: s})
		}
		var all []string
		cursor := ""
		for {
			page, err := r.session.ListSources(t.Context(), signals.SourcesRequest{
				States: []signals.SourceState{signals.StateRemoved}, Limit: signals.MaxPageSize, Cursor: cursor,
			})
			require.NoError(t, err)
			all = append(all, ids(page)...)
			if page.Next == "" {
				break
			}
			cursor = page.Next
		}
		require.Len(t, all, MaxRemovedSources+len(pinned), "the latest thousand, and the pinned ones that are older")
		for _, id := range pinned {
			require.True(t, slicesContains(all, id), id)
		}
		r.close()
	})
}

func slicesContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

const summaryWait = SummaryInterval

func TestAResolverThatClosesItsEventsWhileTheSessionFollowsIsToldInTheSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		close(r.events)
		synctest.Wait()
		r.clock.Advance(SummaryInterval)
		synctest.Wait()
		sums := r.sink.summaries()
		require.True(t, sums[len(sums)-1].CatalogStopped)
		r.close()
	})
}

func TestTheEventsOfAResolverThatEndedWithTheSessionAreNotReportedAsAStoppedCatalog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		r.close()
		close(r.events)
		synctest.Wait()
		for _, s := range r.sink.summaries() {
			require.False(t, s.CatalogStopped)
		}
	})
}

func TestASourceThatEndsWithAReasonIsEndedAndNotFailedNorRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := buildRig(t, []LogSource{pod("a", nil), pod("b", nil)})
		r.opener("a").err = EndedError{Reason: "the container never restarted"}
		r.start()
		r.flush()
		require.Equal(t, signals.StateEnded, r.sink.lastState("a"))
		require.Equal(t, 1, r.opener("a").opens(), "it is not tried again")
		require.Contains(t, r.sink.bodies(), "ended: the container never restarted")
		r.clock.Advance(summaryWait)
		synctest.Wait()
		sums := r.sink.summaries()
		require.Zero(t, *sums[len(sums)-1].Failed, "an ended source is not a failure")
		r.opener("a").mu.Lock()
		r.opener("a").err = nil
		r.opener("a").mu.Unlock()
		r.event(SourceEvent{Type: SourceUpdated, Source: LogSource{
			ID: "a", Kind: "pod", Label: "pod a", Default: true, Instance: "i2",
		}, Reason: "a new container"})
		require.Equal(t, 2, r.opener("a").opens(), "a new instance opens an ended source again")
		r.close()
	})
}

func TestAnInstanceThatIsNotThereIsPendingAndANewOneOpensTheSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waiting := pod("a", nil)
		waiting.Instance = ""
		r := newStreamRig(t, []LogSource{waiting, pod("b", nil)})
		require.Equal(t, 0, r.opener("a").opens())
		pending := signals.SourcesRequest{States: []signals.SourceState{signals.StatePending}}
		page, err := r.session.ListSources(t.Context(), pending)
		require.NoError(t, err)
		require.Equal(t, []string{"a"}, ids(page))
		r.event(SourceEvent{Type: SourceUpdated, Source: pod("a", nil), Reason: "the pod started"})
		require.Equal(t, 1, r.opener("a").opens())
		r.opener("a").stream(0).write(ts(1, "hello"))
		synctest.Wait()
		r.flush()
		require.Equal(t, []string{"hello"}, r.sink.bodies(), "a source that was never opened was not restarted")
		r.close()
	})
}

func TestANewInstanceOfAStreamingSourceOpensFromItsStartAfterTheOldStreamEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		r.opener("a").stream(0).write(ts(1, "old"))
		synctest.Wait()
		next := pod("a", nil)
		next.Instance = "i2"
		r.event(SourceEvent{Type: SourceUpdated, Source: next, Reason: "the container restarted"})
		require.Equal(t, 1, r.opener("a").opens(), "the old stream is allowed to finish")
		pending := signals.SourcesRequest{States: []signals.SourceState{signals.StatePending}}
		page, err := r.session.ListSources(t.Context(), pending)
		require.NoError(t, err)
		require.Equal(t, []string{"a"}, ids(page), "the new instance is pending until it opens")

		r.opener("a").stream(0).write(ts(2, "old, the last line"))
		r.opener("a").stream(0).end()
		synctest.Wait()
		require.Equal(t, 2, r.opener("a").opens(), "the old stream ended")
		r.opener("a").stream(1).write(ts(3, "new"))
		synctest.Wait()
		r.flush()
		require.Equal(t, []string{
			"old", "old, the last line", "restarted: the container restarted", "new",
		}, r.sink.bodies())
		require.Nil(t, r.opener("a").request(1).Resume, "a new instance opens from its start")
		r.close()
	})
}

func TestTwoNewInstancesWhileTheOldStreamRunsOpenTheLatestOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		for _, instance := range []string{"i2", "i3"} {
			next := pod("a", nil)
			next.Instance = instance
			r.event(SourceEvent{Type: SourceUpdated, Source: next, Reason: "the container restarted"})
		}
		require.Equal(t, 1, r.opener("a").opens())
		r.opener("a").stream(0).end()
		synctest.Wait()
		require.Equal(t, 2, r.opener("a").opens(), "the latest instance opens, and the one before it never does")
		r.opener("a").stream(1).write(ts(1, "latest"))
		synctest.Wait()
		r.flush()
		require.Contains(t, r.sink.bodies(), "latest")
		r.close()
	})
}

func TestANewInstanceCutsAnOldStreamThatDoesNotEndAtTheGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		next := pod("a", nil)
		next.Instance = "i2"
		r.event(SourceEvent{Type: SourceUpdated, Source: next, Reason: "the container restarted"})
		require.Equal(t, 1, r.opener("a").opens())
		r.clock.Advance(ReplaceGrace)
		synctest.Wait()
		require.Equal(t, 2, r.opener("a").opens())
		select {
		case <-r.opener("a").stream(0).closed:
		default:
			t.Fatal("the old stream was not cut")
		}
		r.close()
	})
}

func TestACrashloopingSourceNeverFailsTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := buildRig(t, []LogSource{pod("crash", nil), pod("steady", nil)})
		crash := r.opener("crash")
		crash.mu.Lock()
		crash.err = errors.New("connection reset")
		crash.mu.Unlock()
		r.start()
		for range 2000 {
			r.clock.Advance(ReconnectMaxDelay + StartInterval)
			synctest.Wait()
		}
		require.GreaterOrEqual(t, crash.opens(), 2000)
		r.opener("steady").stream(0).write(ts(1, "still here"))
		synctest.Wait()
		r.flush()
		require.Equal(t, []string{"still here"}, r.sink.bodies(), "the steady source streams through it")
		_, sources := r.sink.tableEntries()
		require.Equal(t, 1, sources, "the source that wrote nothing has no entry, whatever it cost")
		_, err := r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.NoError(t, err)
		r.close()
		require.Zero(t, r.l.scheduled.Load(), "no reader is left")
	})
}

func TestASessionThatDoesNotFollowCompletesAndThenRefusesItsCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)}, func(req *signals.OpenRequest) { req.Follow = false })
		o := r.opener("a")
		o.stream(0).write(ts(1, "only line"))
		synctest.Wait()
		require.NoError(t, o.stream(0).w.Close())
		synctest.Wait()
		r.flush()
		r.clock.Advance(SummaryInterval) // the last counts are reported before the end
		synctest.Wait()
		ended := r.sink.ended()
		require.Len(t, ended, 1)
		require.Equal(t, signals.EndCompleted, ended[0].Cause)
		require.Equal(t, []string{"only line"}, r.sink.bodies())
		_, err := r.session.Update(t.Context(), signals.DefaultSelection())
		require.ErrorIs(t, err, signals.ErrSessionEnded)
		_, err = r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.ErrorIs(t, err, signals.ErrSessionEnded)
		_, err = r.session.ListFacetValues(t.Context(), signals.FacetValuesRequest{Key: "namespace"})
		require.ErrorIs(t, err, signals.ErrSessionEnded)
		require.NoError(t, r.session.Close(t.Context()), "a session that ended is closed without an error")
	})
}

func TestCloseEndsEverythingAndNothingIsSentAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil), pod("b", nil)})
		r.opener("a").stream(0).write(ts(1, "before"))
		synctest.Wait()
		r.close()
		sent := r.sink.rows()
		events := len(r.sink.events)
		require.NoError(t, r.session.Close(t.Context()), "the second close is not an error")
		_, err := r.session.Update(t.Context(), signals.DefaultSelection())
		require.ErrorIs(t, err, signals.ErrSessionEnded)
		select {
		case <-r.opener("b").stream(0).closed:
		default:
			t.Fatal("a stream was left open")
		}
		r.clock.Advance(ReconnectMaxDelay)
		synctest.Wait()
		require.Equal(t, sent, r.sink.rows())
		require.Len(t, r.sink.events, events)
		require.Zero(t, r.l.scheduled.Load())
	})
}

func TestCancellingTheContextOfOpenEndsTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		r.cancel(context.Canceled)
		synctest.Wait()
		_, err := r.session.ListSources(t.Context(), signals.SourcesRequest{})
		require.ErrorIs(t, err, signals.ErrSessionEnded)
		require.Zero(t, r.l.scheduled.Load())
	})
}

func TestAResolverThatListsMoreSourcesThanASessionHoldsIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Past both bounds: of what a session holds, and of what it looks at of one listing.
		big := make([]LogSource, maxExamined+500)
		for i := range big {
			big[i] = pod("s"+strconv.Itoa(i), nil)
			big[i].Default = false
		}
		r := newStreamRig(t, big, func(req *signals.OpenRequest) { req.Selection = signals.Selection{} })
		page, err := r.session.ListSources(t.Context(), signals.SourcesRequest{Limit: 1})
		require.NoError(t, err)
		require.Equal(t, MaxCatalogSources, *page.Total)
		require.NoError(t, page.Validate())
		out := len(big) - MaxCatalogSources
		require.Equal(t, out, r.leftOut(), "what the catalog had no room for, and what was not looked at")

		refused := big[MaxCatalogSources]
		r.event(SourceEvent{Type: SourceUpdated, Source: refused})
		require.Equal(t, out, r.leftOut(), "a source that is refused again is the same source")
		r.event(SourceEvent{Type: SourceRemoved, Source: big[0]})
		r.event(SourceEvent{Type: SourceUpdated, Source: refused})
		require.Equal(t, out-1, r.leftOut(), "it is admitted once there is room")
		r.close()
	})
}

func TestASlowResolverIsCancelledWithTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		l, err := NewService(ProviderOptions{Resources: map[string]Resource{"core/v1/Pod": {
			Resolve: func(context.Context, ResolveRequest) (*ResolveResult, error) {
				<-block // a resolver that does not return, and ignores its context
				return &ResolveResult{}, nil
			},
		}}})
		require.NoError(t, err)
		ctx, cancel := context.WithCancelCause(t.Context())
		done := make(chan error, 1)
		go func() {
			_, openErr := l.Open(ctx, openRequest(), newSink(t))
			done <- openErr
		}()
		synctest.Wait()
		cancel(context.Canceled)
		synctest.Wait()
		select {
		case got := <-done:
			require.ErrorIs(t, got, context.Canceled)
		default:
			t.Fatal("Open went on waiting for the resolver after its context ended")
		}
	})
}

func TestOpenRefusesAnOriginTheProviderHasNoLogsFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, err := NewService(ProviderOptions{})
		require.NoError(t, err)
		_, err = l.Open(t.Context(), openRequest(), newSink(t))
		require.Equal(t, signals.FailUnsupported, signals.ProviderErrorKindOf(err))
	})
}
