package logs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// rig drives an engine by hand: the time is a field, the readers are numbers, and nothing runs but what a test calls.

type rig struct {
	t     *testing.T
	e     *engine
	now   time.Time
	ids   map[SourceRef]string
	next  SourceRef
	gens  map[SourceRef]uint64
	other []action
	reqs  map[SourceRef][]StreamRequest
}

func identity(d time.Duration) time.Duration { return d }

func newRig(t *testing.T, mutate ...func(*engineConfig)) *rig {
	t.Helper()
	r := &rig{
		t: t, now: epoch, ids: map[SourceRef]string{}, gens: map[SourceRef]uint64{}, reqs: map[SourceRef][]StreamRequest{},
	}
	cfg := engineConfig{
		Now: func() time.Time { return r.now }, Jitter: identity, Follow: true, Limit: 100, Ceiling: 100,
		Classify: classifyFailure,
	}
	for _, m := range mutate {
		m(&cfg)
	}
	r.e = newEngine(cfg)
	return r
}

func (r *rig) add(id string, rank ...int64) SourceRef {
	r.t.Helper()
	r.next++
	ref := r.next
	r.ids[ref] = id
	src := Source{
		Ref: ref, ID: id, Rank: rank, Intro: Introduction{Source: ref, ID: id, Subject: 1},
		Open: func(context.Context, StreamRequest) (io.ReadCloser, error) { return nil, io.EOF },
	}
	require.NoError(r.t, r.e.add(src))
	return ref
}

// addWanted adds a source and has the selection cover it.
func (r *rig) addWanted(id string, rank ...int64) SourceRef {
	ref := r.add(id, rank...)
	r.e.want(SourceWant{Ref: ref, Selected: true, Pinned: false})
	return ref
}

func (r *rig) advance(d time.Duration) {
	r.now = r.now.Add(d)
	r.e.tick(r.now)
}

// take returns the readers that were started, and keeps the other actions for what asks for them.
func (r *rig) take() []action {
	var starts []action
	for _, a := range r.e.take() {
		if a.kind == actStart {
			r.gens[a.ref] = a.gen
			r.reqs[a.ref] = append(r.reqs[a.ref], a.req)
			starts = append(starts, a)
			continue
		}
		r.other = append(r.other, a)
	}
	return starts
}

func (r *rig) startedIDs() []string {
	var ids []string
	for _, a := range r.take() {
		ids = append(ids, r.ids[a.ref])
	}
	return ids
}

func (r *rig) stateOf(ref SourceRef) signals.SourceState {
	st, _, ok := r.e.state(ref)
	require.True(r.t, ok)
	return st
}

func (r *rig) open(ref SourceRef) {
	r.t.Helper()
	require.NotZero(r.t, r.gens[ref], "source %s was not started", r.ids[ref])
	r.e.opened(ref, r.gens[ref], false)
}

func (r *rig) end(ref SourceRef, err error) { r.e.done(ref, r.gens[ref], err) }

func (r *rig) stops() []string {
	var ids []string
	r.take()
	for _, a := range r.other {
		if a.kind == actStop {
			ids = append(ids, r.ids[a.ref])
		}
	}
	r.other = slices.DeleteFunc(r.other, func(a action) bool { return a.kind == actStop })
	return ids
}

func (r *rig) lines(ref SourceRef) []string {
	var texts []string
	r.take()
	for _, a := range r.other {
		if a.kind == actLine && a.ref == ref {
			texts = append(texts, a.text)
		}
	}
	r.other = slices.DeleteFunc(r.other, func(a action) bool { return a.kind == actLine && a.ref == ref })
	return texts
}

// failNow makes the stream of a source fail the way that an error says: a permanent failure is the failure of an
// opening, which no stream is open for, and any other is the break of a stream that had opened.
func (r *rig) failNow(ref SourceRef, err error) {
	r.t.Helper()
	if _, permanent := classifyFailure(err); !permanent {
		r.open(ref)
	}
	r.end(ref, err)
}

var (
	errGone      = signals.NotFound(nil)
	errInvalid   = signals.Invalid(nil)
	errTransient = errors.New("connection reset")
)

// The opening pace.

func TestTheOpeningPaceIsTenThenOnePer100ms(t *testing.T) {
	r := newRig(t)
	for i := range 25 {
		r.addWanted(fmt.Sprintf("s%02d", i))
	}
	require.Equal(t, []string{"s00", "s01", "s02", "s03", "s04", "s05", "s06", "s07", "s08", "s09"}, r.startedIDs(),
		"a burst of ten, best first")
	at, ok := r.e.deadline()
	require.True(t, ok)
	require.Equal(t, epoch.Add(StartInterval), at, "the next start is allowed one interval from now")

	r.advance(StartInterval - time.Nanosecond)
	require.Empty(t, r.startedIDs(), "not before the interval")
	r.advance(time.Nanosecond)
	require.Equal(t, []string{"s10"}, r.startedIDs())
	r.advance(3 * StartInterval)
	require.Equal(t, []string{"s11", "s12", "s13"}, r.startedIDs())

	r.advance(time.Hour) // a long quiet gives the burst back, and ten more come at once
	require.Len(t, r.startedIDs(), StartBurst, "at most the burst at once")
	at, ok = r.e.deadline()
	require.True(t, ok)
	require.Equal(t, r.now.Add(StartInterval), at)
	r.advance(StartInterval)
	require.Len(t, r.startedIDs(), 1, "and the last one an interval after")
	_, ok = r.e.deadline()
	require.False(t, ok, "nothing waits for a start: no deadline")
}

// The order of the slots.

func TestFreeSlotsGoToTheWaitingSourcesInTheOrderPinRankID(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 2 })
	p1 := r.add("p1", 0)
	r.e.want(SourceWant{Ref: p1, Selected: true, Pinned: true})
	p2 := r.add("p2", 0)
	r.e.want(SourceWant{Ref: p2, Selected: true, Pinned: true})
	require.Equal(t, []string{"p1", "p2"}, r.startedIDs())
	r.open(p1)
	r.open(p2)
	u1 := r.addWanted("u1", 3)
	u2 := r.addWanted("u2", 1)
	u3 := r.addWanted("u3", 2)
	u4 := r.addWanted("u4", 2) // the same rank as u3: the id decides
	q := r.add("q", 9)
	r.e.want(SourceWant{Ref: q, Selected: true, Pinned: true}) // a pin, whatever its rank, and no pin to take a slot from
	require.Empty(t, r.stops())
	st, why, _ := r.e.state(u1)
	require.Equal(t, signals.StateWaiting, st)
	require.Equal(t, signals.WaitingLimit, why)

	var order []string
	for _, ref := range []SourceRef{p1, p2, q, u2, u3, u4} {
		r.end(ref, nil) // its stream ends, and its slot goes to the best that waits
		next := r.startedIDs()
		order = append(order, next...)
		if len(next) > 0 {
			r.open(r.next0(next[0]))
		}
	}
	require.Equal(t, []string{"q", "u2", "u3", "u4", "u1"}, order)
	_ = u1
	_ = u2
	_ = u3
	_ = u4
}

// next0 finds the handle of a source by its id.
func (r *rig) next0(id string) SourceRef {
	for ref, s := range r.ids {
		if s == id {
			return ref
		}
	}
	r.t.Fatalf("no source %q", id)
	return 0
}

// Rule 1: a source that streams keeps streaming: nothing compares the ranks of sources that hold slots.
func TestAStreamingSourceIsNotStoppedForABetterRank(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	a := r.addWanted("a", 9)
	require.Equal(t, []string{"a"}, r.startedIDs())
	r.open(a)
	b := r.addWanted("b", 1)
	require.Empty(t, r.stops())
	require.Empty(t, r.startedIDs())
	require.Equal(t, signals.StateStreaming, r.stateOf(a))
	require.Equal(t, signals.StateWaiting, r.stateOf(b))
}

// Rule 2: a pin takes a free slot and, when none is free, the slot of the lowest-ordered source that is not pinned. It
// never takes one of a pin.
func TestAPinTakesTheSlotOfTheLowestOrderedUnpinnedSourceAndNeverOfAPin(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 2 })
	a := r.addWanted("a", 1)
	b := r.addWanted("b", 2)
	require.Equal(t, []string{"a", "b"}, r.startedIDs())
	r.open(a)
	r.open(b)
	c := r.add("c", 5)
	r.e.want(SourceWant{Ref: c, Selected: true, Pinned: true})
	require.Equal(t, []string{"b"}, r.stops(), "the lowest-ordered unpinned source gives its slot up")
	r.end(b, context.Canceled)
	require.Equal(t, []string{"c"}, r.startedIDs())
	require.Equal(t, signals.StateWaiting, r.stateOf(b))

	r.open(c)
	d := r.add("d", 0)
	r.e.want(SourceWant{Ref: d, Selected: true, Pinned: true})
	require.Equal(t, []string{"a"}, r.stops(), "a second pin takes the one that is left")
	r.end(a, context.Canceled)
	require.Equal(t, []string{"d"}, r.startedIDs())

	r.open(d)
	e := r.add("e", 0)
	r.e.want(SourceWant{Ref: e, Selected: true, Pinned: true})
	require.Empty(t, r.stops(), "a pin never takes the slot of a pin")
	require.Equal(t, signals.StateWaiting, r.stateOf(e))
}

// Rule 4: lowering the limit stops unpinned sources, lowest first, and then pins.
func TestLoweringTheLimitStopsUnpinnedSourcesLowestFirstThenPins(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 4 })
	p := r.add("p", 0)
	r.e.want(SourceWant{Ref: p, Selected: true, Pinned: true})
	var refs []SourceRef
	for i := range 3 {
		refs = append(refs, r.addWanted("u"+strconv.Itoa(i), int64(i)))
	}
	require.Len(t, r.startedIDs(), 4)
	r.open(p)
	for _, ref := range refs {
		r.open(ref)
	}
	r.e.setLimit(2)
	require.Equal(t, []string{"u2", "u1"}, r.stops(), "the lowest first, and the pin and the best stay")
	r.e.setLimit(1)
	require.Equal(t, []string{"u0"}, r.stops())
	r.e.setLimit(1000)
	require.Equal(t, 100, r.e.cfg.Limit, "the ceiling holds")
	r.e.setLimit(0)
	require.Equal(t, 100, r.e.cfg.Limit, "a limit below one changes nothing")
}

func TestASourceThatLeavesTheSelectionOrTheCatalogGivesUpItsSlot(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	a := r.addWanted("a", 1)
	b := r.addWanted("b", 2)
	require.Equal(t, []string{"a"}, r.startedIDs())
	r.open(a)
	r.e.want(SourceWant{Ref: a, Selected: false, Pinned: false})
	require.Equal(t, []string{"a"}, r.stops())
	r.end(a, context.Canceled)
	require.Equal(t, []string{"b"}, r.startedIDs())
	require.Equal(t, signals.StateAvailable, r.stateOf(a))
	r.open(b)
	r.e.remove(b)
	require.Equal(t, []string{"b"}, r.stops())
	r.end(b, context.Canceled)
	_, _, ok := r.e.state(b)
	require.False(t, ok, "a source that was removed is forgotten")
	require.Zero(t, r.e.holders)
}

// A reader that was told to stop and opens its stream before it has noticed does not make its source stream again: the
// source waits for the slot that it gave up (found by FuzzEngine).
func TestAStreamThatOpensAfterItsReaderWasToldToStopLeavesItsSourceWaiting(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	a := r.addWanted("a", 2)
	require.Equal(t, []string{"a"}, r.startedIDs())
	p := r.add("p", 9)
	r.e.want(SourceWant{Ref: p, Selected: true, Pinned: true})
	require.Equal(t, []string{"a"}, r.stops())
	r.open(a) // the stream of a opened as the stop was given
	require.Equal(t, signals.StateWaiting, r.stateOf(a))
	r.end(a, context.Canceled)
	require.Equal(t, []string{"p"}, r.startedIDs())
	requireEngineConsistent(t, r.e)
}

// The bounds of what a session schedules.

func TestAtMostMaxSourcesAreScheduled(t *testing.T) {
	r := newRig(t)
	for i := range MaxSources {
		require.NoError(t, r.e.add(Source{
			Ref: SourceRef(i + 1), ID: "s" + strconv.Itoa(i), Intro: Introduction{Source: SourceRef(i + 1), ID: "s", Subject: 1},
		}))
	}
	more := Source{Ref: MaxSources + 1, ID: "more", Intro: Introduction{Source: MaxSources + 1, ID: "more", Subject: 1}}
	require.ErrorIs(t, r.e.add(more), ErrTooManySources)
	r.e.remove(1)
	require.NoError(t, r.e.add(more), "a source that was removed leaves room")
}

func TestASourceThatIsNotValidIsRefusedAndHoldsNothing(t *testing.T) {
	good := Introduction{Source: 1, ID: "a", Subject: 1}
	for name, tc := range map[string]struct {
		src  Source
		want error
	}{
		"no id":           {Source{Ref: 1, Intro: good}, ErrBadSource},
		"an id too long":  {Source{Ref: 1, ID: strings.Repeat("a", signals.MaxSourceIDBytes+1), Intro: good}, ErrBadSource},
		"an id not UTF-8": {Source{Ref: 1, ID: "a\xff", Intro: good}, ErrBadSource},
		"too long a rank": {Source{Ref: 1, ID: "a", Rank: make([]int64, MaxSourceRankValues+1), Intro: good}, ErrBadSource},
		"an entry of another": {
			Source{Ref: 1, ID: "a", Intro: Introduction{Source: 2, ID: "a", Subject: 1}}, ErrBadSource,
		},
		"an entry that is wrong": {Source{Ref: 1, ID: "a", Intro: Introduction{Source: 1, ID: "", Subject: 1}}, ErrBadSource},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			require.ErrorIs(t, r.e.add(tc.src), tc.want)
			_, _, ok := r.e.state(1)
			require.False(t, ok)
		})
	}
	r := newRig(t)
	require.NoError(t, r.e.add(Source{Ref: 1, ID: "a", Intro: good}))
	require.ErrorIs(t, r.e.add(Source{Ref: 1, ID: "b", Intro: good}), ErrDuplicateSource)
	good2 := Introduction{Source: 2, ID: "a", Subject: 1}
	require.ErrorIs(t, r.e.add(Source{Ref: 2, ID: "a", Intro: good2}), ErrDuplicateSource, "an id is one source")
}

// The breaker.

func TestThreePermanentFailuresOfOneClassInARowHoldPromotionsBack(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	var refs []SourceRef
	for i := range 5 {
		refs = append(refs, r.addWanted("s"+strconv.Itoa(i), int64(i)))
	}
	for i := range BreakerThreshold {
		require.Equal(t, []string{"s" + strconv.Itoa(i)}, r.startedIDs())
		r.failNow(refs[i], errGone)
		require.Equal(t, signals.StateFailed, r.stateOf(refs[i]))
	}
	require.Empty(t, r.startedIDs(), "after three of a class no waiting source is promoted")
	st, why, _ := r.e.state(refs[BreakerThreshold])
	require.Equal(t, signals.StateWaiting, st)
	require.Equal(t, signals.WaitingBreaker, why)
	require.Zero(t, r.e.holders, "the sources that failed hold no slot, and no goroutine is left to run for them")
}

func TestAFailureOfAnotherClassStartsTheRunAgain(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	var refs []SourceRef
	for i := range 5 {
		refs = append(refs, r.addWanted("s"+strconv.Itoa(i), int64(i)))
	}
	for i, err := range []error{errGone, errGone, errInvalid, errInvalid} {
		require.Equal(t, []string{"s" + strconv.Itoa(i)}, r.startedIDs())
		r.failNow(refs[i], err)
	}
	require.Equal(t, []string{"s4"}, r.startedIDs(), "two of one class and two of another are not three in a row")
}

func TestASourceThatOpensClosesTheBreaker(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	var refs []SourceRef
	for i := range 6 {
		refs = append(refs, r.addWanted("s"+strconv.Itoa(i), int64(i)))
	}
	for i := range BreakerThreshold {
		r.take()
		r.failNow(refs[i], errGone)
	}
	require.Empty(t, r.startedIDs())
	at, ok := r.e.deadline()
	require.True(t, ok, "the breaker lets a source through after a backoff")
	require.Equal(t, epoch.Add(backoff(1, identity)), at)

	r.advance(backoff(1, identity))
	require.Equal(t, []string{"s3"}, r.startedIDs(), "the probe is the best that waits")
	r.open(refs[3])
	r.end(refs[3], nil) // it opened, and its stream ended
	require.Equal(t, []string{"s4"}, r.startedIDs(), "the breaker is closed: the next source is promoted at once")
}

func TestAProbeThatFailsTheSameWayArmsTheNextOneWithALongerBackoff(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	var refs []SourceRef
	for i := range 8 {
		refs = append(refs, r.addWanted("s"+strconv.Itoa(i), int64(i)))
	}
	for i := range BreakerThreshold {
		r.take()
		r.failNow(refs[i], errGone)
	}
	for probe := 1; probe <= 4; probe++ {
		at, ok := r.e.deadline()
		require.True(t, ok)
		require.Equal(t, r.now.Add(backoff(probe, identity)), at, "probe %d", probe)
		r.advance(backoff(probe, identity))
		require.Equal(t, []string{"s" + strconv.Itoa(BreakerThreshold+probe-1)}, r.startedIDs())
		r.failNow(refs[BreakerThreshold+probe-1], errGone)
	}
}

func TestEverySourceReconnectingHoldsPromotionsBack(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 3 })
	a := r.addWanted("a", 1)
	b := r.addWanted("b", 2)
	r.take()
	r.failNow(a, errTransient)
	r.failNow(b, errTransient)
	require.Equal(t, signals.StateReconnecting, r.stateOf(a))
	c := r.addWanted("c", 3)
	require.Empty(t, r.startedIDs(), "a slot is free, and nothing is promoted while every source is reconnecting")
	st, why, _ := r.e.state(c)
	require.Equal(t, signals.StateWaiting, st)
	require.Equal(t, signals.WaitingBreaker, why)
}

// Reconnecting.

func TestReconnectBacksOffFrom1sTo30sWithJitter(t *testing.T) {
	want := []int{1, 2, 4, 8, 16, 30, 30, 30}
	r := newRig(t)
	a := r.addWanted("a")
	for i, w := range want {
		require.Len(t, r.take(), 1, "opening %d", i+1)
		r.failNow(a, errTransient)
		require.Equal(t, signals.StateReconnecting, r.stateOf(a))
		at, ok := r.e.deadline()
		require.True(t, ok)
		delay := time.Duration(w) * time.Second
		require.Equal(t, r.now.Add(delay), at, "after failure %d", i+1)
		r.advance(delay)
	}

	// The jitter spreads the delay and never takes it outside the bounds.
	for jitter, want := range map[string]struct {
		fn    func(time.Duration) time.Duration
		first time.Duration
		last  time.Duration
	}{
		"doubling": {func(d time.Duration) time.Duration { return 2 * d }, 2 * time.Second, ReconnectMaxDelay},
		"too small": {
			func(time.Duration) time.Duration { return time.Millisecond }, ReconnectInitialDelay, ReconnectInitialDelay,
		},
		"too large": {func(time.Duration) time.Duration { return time.Hour }, ReconnectMaxDelay, ReconnectMaxDelay},
	} {
		require.Equal(t, want.first, backoff(1, want.fn), jitter)
		require.Equal(t, want.last, backoff(40, want.fn), jitter)
	}
	require.Equal(t, ReconnectInitialDelay, backoff(0, identity), "a count below one is the first try")
	require.Equal(t, ReconnectInitialDelay, backoff(-3, identity))
}

func TestAStreamThatWasOpenLongEnoughStartsTheBackoffOver(t *testing.T) {
	r := newRig(t)
	a := r.addWanted("a")
	for range 4 {
		r.take()
		r.failNow(a, errTransient)
		at, _ := r.e.deadline()
		r.advance(at.Sub(r.now))
	}
	r.take()
	r.open(a)
	r.advance(StableAfter)
	r.end(a, errTransient)
	at, _ := r.e.deadline()
	require.Equal(t, r.now.Add(ReconnectInitialDelay), at, "stable for %s: the next failure starts over", StableAfter)
}

func TestASessionThatDoesNotFollowFailsASourceAfterFiveAttemptsAndHoldsNothingBack(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Follow = false; c.Limit = 1 })
	a := r.addWanted("a", 1)
	b := r.addWanted("b", 2)
	for attempt := 1; attempt <= MaxAttemptsWithoutFollow; attempt++ {
		require.Len(t, r.take(), 1, "attempt %d", attempt)
		r.failNow(a, errTransient)
		if attempt < MaxAttemptsWithoutFollow {
			at, _ := r.e.deadline()
			r.advance(at.Sub(r.now))
		}
	}
	require.Equal(t, signals.StateFailed, r.stateOf(a))
	require.Equal(t, []string{"b"}, r.startedIDs(), "its failure is not one of a run of permanent ones: b is promoted")
	require.Equal(t, signals.StateConnecting, r.stateOf(b))
}

func TestASessionThatFollowsKeepsTryingForAsLongAsTheSourceIsSelected(t *testing.T) {
	r := newRig(t)
	a := r.addWanted("a")
	for range 200 {
		require.Len(t, r.take(), 1)
		r.failNow(a, errTransient)
		at, ok := r.e.deadline()
		require.True(t, ok)
		r.advance(at.Sub(r.now))
	}
	require.Equal(t, signals.StateConnecting, r.stateOf(a))
}

func TestAStreamThatEndsCleanlyEndsTheSourceAndFreesTheSlot(t *testing.T) {
	for name, err := range map[string]error{"nil": nil, "EOF": io.EOF} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			a := r.addWanted("a")
			r.take()
			r.open(a)
			r.end(a, err)
			require.Equal(t, signals.StateEnded, r.stateOf(a))
			require.Zero(t, r.e.holders)
			_, ok := r.e.deadline()
			require.False(t, ok, "an ended source waits for nothing")
		})
	}
}

func TestASourceThatEndsWithAReasonIsEndedNotFailedAndLeavesTheBreakerAlone(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	a := r.addWanted("a", 1)
	r.addWanted("b", 2)
	r.take()
	r.open(a)
	r.end(a, fmt.Errorf("closing: %w", EndedError{Reason: "the container was deleted"}))
	require.Equal(t, signals.StateEnded, r.stateOf(a))
	require.Equal(t, []string{"b"}, r.startedIDs())
	require.Equal(t, []string{"ended: the container was deleted"}, r.lines(a))
	require.Zero(t, r.e.br.run)
}

func TestAFailedSourceSaysSoInTheWordsOfItsClassAndNeverInTheTextOfItsError(t *testing.T) {
	r := newRig(t)
	a := r.addWanted("a")
	r.take()
	r.failNow(a, signals.NotFound(errors.New("secret token in a message")))
	require.Equal(t, signals.StateFailed, r.stateOf(a))
	require.Equal(t, []string{"failed: it was not found"}, r.lines(a))
}

// A permanent failure of a pin is asked about again when the pin is made again.
func TestAPinOnAFailedSourceAsksForAnotherTry(t *testing.T) {
	r := newRig(t)
	a := r.addWanted("a")
	r.take()
	r.failNow(a, errGone)
	require.Equal(t, signals.StateFailed, r.stateOf(a))
	r.e.want(SourceWant{Ref: a, Selected: true, Pinned: true})
	require.Equal(t, []string{"a"}, r.startedIDs())
}

// The tail budget.

// The sources of a selection open with the same share, the first of them too.
func TestTheSourcesThatAreSelectedTogetherShareTheTailBudgetEqually(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.TailBudget = 1000 })
	wants := make([]SourceWant, 5)
	for i := range wants {
		wants[i] = SourceWant{Ref: r.add("s" + strconv.Itoa(i)), Selected: true, Pinned: false}
	}
	r.e.want(wants...)
	starts := r.take()
	require.Len(t, starts, len(wants))
	for _, start := range starts {
		require.Equal(t, int64(200), start.req.TailLines, "source %s", r.ids[start.ref])
	}
}

func TestTheTailBudgetGivesEachSourceAtLeast50Lines(t *testing.T) {
	for _, tc := range []struct {
		name            string
		budget          int64
		limit, selected int
		want            int64
	}{
		{"no budget", 0, 20, 100, 0},
		{"a budget that divides to the minimum", 1000, 20, 100, 50},
		{"a budget that divides to less", 100, 20, 3, 50},
		{"a budget that divides to more", 10_000, 20, 5, 2000},
		{"the limit shares it when more are selected", 4000, 10, 100, 400},
		{"one source", 300, 20, 1, 300},
		{"no source selected is one", 300, 20, 0, 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, func(c *engineConfig) { c.TailBudget = tc.budget; c.Limit = tc.limit })
			for i := range tc.selected {
				r.e.want(SourceWant{Ref: r.add("s" + strconv.Itoa(i)), Selected: true, Pinned: false})
			}
			require.Equal(t, tc.want, r.e.tailShare())
		})
	}
	r := newRig(t, func(c *engineConfig) { c.TailBudget = 100 })
	a := r.addWanted("a")
	require.Equal(t, int64(100), r.take()[0].req.TailLines, "the first opening asks for the share")
	_ = a
}

// Resuming.

func TestAStreamThatBreaksOpensAgainFromWhereTheSourceStopped(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.TailBudget = 500 })
	a := r.addWanted("a")
	r.take()
	r.open(a)
	for _, ts := range []int64{100, 200, 200, 0, 150} { // a line with no time and a line from the past move nothing
		r.e.delivered(a, r.gens[a], ts)
	}
	r.end(a, errTransient)
	at, _ := r.e.deadline()
	r.advance(at.Sub(r.now))
	starts := r.take()
	require.Len(t, starts, 1)
	req := starts[0].req
	require.Equal(t, openResume, starts[0].mode)
	require.EqualValues(t, ResumeMaxLines, req.TailLines)
	require.Equal(t, time.UnixMicro(200), *req.SinceTime)
	require.Equal(t, &Resume{After: time.UnixMicro(200), SkipAt: 2}, req.Resume)
}

func TestASourceThatDeliveredNothingOpensAsItFirstDid(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.TailBudget = 500 })
	a := r.addWanted("a")
	r.take()
	r.failNow(a, errTransient)
	at, _ := r.e.deadline()
	r.advance(at.Sub(r.now))
	starts := r.take()
	require.Equal(t, openFirst, starts[0].mode)
	require.Nil(t, starts[0].req.Resume)
	require.EqualValues(t, 500, starts[0].req.TailLines)
}

func TestAStreamThatDidNotReachThePointOpensWithItsTailAndSaysLinesMayBeMissing(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.TailBudget = 500 })
	a := r.addWanted("a")
	r.take()
	r.open(a)
	r.e.delivered(a, r.gens[a], 100)
	r.end(a, errTransient)
	at, _ := r.e.deadline()
	r.advance(at.Sub(r.now))
	r.take()
	r.open(a)
	r.end(a, ErrResumeCut)
	require.Equal(t, signals.StateConnecting, r.stateOf(a), "it opens again, as the pace allows, and counts no attempt")
	starts := r.take()
	require.Len(t, starts, 1)
	require.Equal(t, openTail, starts[0].mode)
	require.Nil(t, starts[0].req.Resume)
	r.open(a)
	require.Equal(t, []string{"resumed", "some lines may be missing"}, r.lines(a))
}

func TestAResumePointOfTheHostIsUsedForTheFirstOpeningOfThatSourceOnly(t *testing.T) {
	r := newRig(t, func(c *engineConfig) {
		c.Resume = []ResumePoint{{ID: "b", After: 5000, SkipAt: 3}}
	})
	a := r.addWanted("a")
	b := r.addWanted("b")
	starts := r.take()
	require.Len(t, starts, 2)
	byRef := map[SourceRef]action{starts[0].ref: starts[0], starts[1].ref: starts[1]}
	require.Equal(t, openFirst, byRef[a].mode)
	require.Equal(t, openResume, byRef[b].mode)
	require.Equal(t, &Resume{After: time.UnixMicro(5000), SkipAt: 3}, byRef[b].req.Resume)
	require.EqualValues(t, ResumeMaxLines, byRef[b].req.TailLines)
	require.Empty(t, r.e.resumeByID, "a point is used once and not kept")
}

func TestTheResumeStateIsBoundedByTheSourcesAndTheSizeOfAPoint(t *testing.T) {
	points := make([]ResumePoint, MaxResumePoints)
	for i := range points {
		points[i] = ResumePoint{ID: "s" + strconv.Itoa(i), After: 1, SkipAt: 1}
	}
	r := newRig(t, func(c *engineConfig) { c.Resume = points })
	require.Len(t, r.e.resumeByID, MaxResumePoints)
	require.LessOrEqual(t, len(r.e.nodes), MaxSources)
}

// Completion of a session that does not follow.

func TestASessionThatDoesNotFollowIsCompleteWhenEverySourceHasFinished(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Follow = false; c.Limit = 1 })
	a := r.addWanted("a", 1)
	b := r.addWanted("b", 2)
	require.False(t, r.e.complete())
	r.e.seal()
	r.take()
	r.open(a)
	r.end(a, nil)
	require.False(t, r.e.complete(), "b has not run")
	r.take()
	r.open(b)
	require.False(t, r.e.complete())
	r.end(b, nil)
	require.True(t, r.e.complete())
}

func TestASessionThatDoesNotFollowCompletesWithSourcesLeftBehindAnOpenBreaker(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Follow = false; c.Limit = 1 })
	r.e.seal()
	var refs []SourceRef
	for i := range 5 {
		refs = append(refs, r.addWanted("s"+strconv.Itoa(i), int64(i)))
	}
	for i := range BreakerThreshold {
		r.take()
		r.failNow(refs[i], errGone)
		if i < BreakerThreshold-1 {
			require.False(t, r.e.complete())
		}
	}
	require.True(t, r.e.complete(), "nobody waits for the probes of a breaker in a session that ends")
}

func TestASessionThatFollowsIsNeverComplete(t *testing.T) {
	r := newRig(t)
	a := r.addWanted("a")
	r.take()
	r.open(a)
	r.end(a, nil)
	require.False(t, r.e.complete())
}

// Deadlines.

func TestSlotDeadlinesComeFromAHeap(t *testing.T) {
	const n = 1000
	r := newRig(t, func(c *engineConfig) { c.Limit = n * 2; c.Ceiling = n * 2 })
	refs := make([]SourceRef, n+1)
	for i := range refs {
		refs[i] = r.addWanted("s" + strconv.Itoa(i))
	}
	for len(r.e.startQ) > 0 {
		r.take()
		r.advance(StartInterval)
	}
	r.take()
	// Every source but the last reconnects, each with a time of its own.
	for _, ref := range refs[:n] {
		r.failNow(ref, errTransient)
		r.advance(100 * time.Microsecond)
	}
	require.Len(t, r.e.deadlines.nodes, n)

	before := r.e.deadlines.compares
	_, ok := r.e.deadline()
	require.True(t, ok)
	r.e.tick(r.now) // nothing is due
	require.Equal(t, before, r.e.deadlines.compares, "reading the next deadline and finding nothing due touches no slot")

	r.failNow(refs[n], errTransient) // one more source changes
	touched := r.e.deadlines.compares - before
	require.LessOrEqual(t, touched, 2*bits.Len(uint(n)), "one change touches log n slots, not all %d", n)
}

func TestAnEngineThatHasNothingToDoHasNoDeadline(t *testing.T) {
	r := newRig(t)
	_, ok := r.e.deadline()
	require.False(t, ok)
	a := r.addWanted("a")
	r.take()
	r.open(a)
	_, ok = r.e.deadline()
	require.False(t, ok, "a source that streams waits for nothing")
	r.end(a, nil)
	_, ok = r.e.deadline()
	require.False(t, ok)
}
