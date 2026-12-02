package logsv2

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Rule 9.

// lineAt is a line that starts with a timestamp: seconds, and microseconds within the second.
func lineAt(sec, micro int, text string) string { return timestamped(sec, micro*1000, text) }

// deliver feeds lines to a stream, and returns once the scheduler has sent the last of them,
// moving the fake clock in steps of a batch delay until it has.
func (r *rig) deliver(id string, s *fakeStream, lines ...string) {
	r.t.Helper()
	before := len(r.rec.texts(id))
	s.Feed(lines...)
	_, last := splitTimestamp([]byte(lines[len(lines)-1]))
	for range 1000 {
		if slices.Contains(r.rec.texts(id)[before:], string(last)) {
			return
		}
		r.advance(BatchDelay)
		runtime.Gosched()
	}
	r.t.Fatalf("the last line %q of %s was not sent", last, id)
}

// breakAndReconnect breaks the stream of a source with a transient error and lets the
// backoff pass; it returns the stream of the next opening.
func (r *rig) breakAndReconnect(id string, s *fakeStream, opening int) *fakeStream {
	r.t.Helper()
	s.End(errors.New("connection reset"))
	r.waitState(id, StateReconnecting)
	r.advance(r.waitRetry(id))
	return r.waitStreams(id, opening)
}

func TestAReconnectResumesAfterTheLastTimestampAndSkipsWhatWasDelivered(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(1, 0, "one"), lineAt(2, 0, "two"), lineAt(2, 0, "two-b"))

	second := r.breakAndReconnect("a", first, 2)
	req := r.kind.opened("a")[1]
	if req.Resume == nil || !req.Resume.After.Equal(time.UnixMicro(micros(2, 0))) || req.Resume.SkipAt != 2 {
		t.Fatalf("resume %+v, want after 2 s skipping 2", req.Resume)
	}
	if req.TailLines != ResumeMaxLines || req.SinceTime == nil || !req.SinceTime.Equal(time.UnixMicro(micros(2, 0))) {
		t.Fatalf("the reopening asks for %d lines since %v", req.TailLines, req.SinceTime)
	}
	// The stream gives back what it already gave, and one more line at the same timestamp.
	r.deliver("a", second, lineAt(1, 0, "one"), lineAt(2, 0, "two"), lineAt(2, 0, "two-b"), lineAt(2, 0, "two-c"), lineAt(3, 0, "three"))
	want := []string{"one", "two", "two-b", "resumed", "two-c", "three"}
	if got := r.rec.texts("a"); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	if lines := r.rec.allLines(); lines[3].Origin != LogLineOriginSystem || lines[4].N != lines[0].N {
		t.Fatalf("the marker is %+v and a resumed line has n %d, not %d", lines[3], lines[4].N, lines[0].N)
	}
}

// A kind asks its source for the lines since the resume point, with a tail. A source that wrote
// more than the tail meanwhile gives a stream that starts after the point, and the lines between
// are lost: the SDK cannot see them go, but sees that the line at the point did not come back.
func TestAResumeWhoseStreamStartsAfterItsPointSaysThereIsAGap(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(2, 0, "two"))
	second := r.breakAndReconnect("a", first, 2)
	r.deliver("a", second, lineAt(2, 1, "later"), lineAt(3, 0, "three"))
	got := r.rec.texts("a")
	if len(got) != 5 || got[0] != "two" || got[1] != "resumed" || !strings.Contains(got[2], "missing") || got[3] != "later" || got[4] != "three" {
		t.Fatalf("lines %q: the gap is a line before the first line that came after it", got)
	}
	if lines := r.rec.allLines(); lines[2].Origin != LogLineOriginSystem || lines[2].N != lines[0].N {
		t.Fatalf("the gap is %+v, and the lines of the source have n %d", lines[2], lines[0].N)
	}
}

func TestAResumeThatGetsFewerLinesAtItsPointThanWereDeliveredSaysThereIsAGap(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(2, 0, "two"), lineAt(2, 0, "two-b"))
	second := r.breakAndReconnect("a", first, 2)
	r.deliver("a", second, lineAt(2, 0, "two"), lineAt(3, 0, "three"))
	got := r.rec.texts("a")
	if len(got) != 5 || got[2] != "resumed" || !strings.Contains(got[3], "missing") || got[4] != "three" {
		t.Fatalf("lines %q", got)
	}
}

func TestAResumeThatGetsEveryLineAtItsPointBackSaysNothingOfAGap(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(2, 0, "two"), lineAt(2, 0, "two-b"))
	second := r.breakAndReconnect("a", first, 2)
	r.deliver("a", second, lineAt(1, 0, "one"), lineAt(2, 0, "two"), lineAt(2, 0, "two-b"), lineAt(3, 0, "three"))
	if got, want := r.rec.texts("a"), []string{"two", "two-b", "resumed", "three"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

func TestAResumeMayDropAsManyAsOneThousandLines(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(5, 0, "five"))
	second := r.breakAndReconnect("a", first, 2)
	old := make([]string, ResumeMaxLines-1) // with the line at the resume point, the thousandth
	for i := range old {
		old[i] = lineAt(1, i, "old")
	}
	r.deliver("a", second, append(append(old, lineAt(5, 0, "five")), lineAt(6, 0, "six"))...)
	if got, want := r.rec.texts("a"), []string{"five", "resumed", "six"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	if n := len(r.kind.opened("a")); n != 2 {
		t.Fatalf("%d openings: a resume that fits its bound is not opened again", n)
	}
}

func TestAResumeThatCannotReachItsPointInOneThousandLinesOpensWithItsTailAndSaysThereIsAGap(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withTail(100))
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(5, 0, "five"))
	second := r.breakAndReconnect("a", first, 2)
	old := make([]string, ResumeMaxLines+1)
	for i := range old {
		old[i] = lineAt(1, i, "old")
	}
	second.Feed(old...)
	r.waitClosed(second)
	r.waitOpens("a", 3)
	tail := r.kind.opened("a")[2]
	if tail.Resume != nil || tail.TailLines != 100 {
		t.Fatalf("third opening %+v: a source that cannot resume opens with its tail", tail)
	}
	third := r.waitStreams("a", 3)
	r.deliver("a", third, lineAt(9, 0, "tail-1"), lineAt(9, 1, "tail-2"))
	got := r.rec.texts("a")
	if len(got) != 4 || got[0] != "five" || !strings.Contains(got[1], "missing") || got[2] != "tail-1" || got[3] != "tail-2" {
		t.Fatalf("lines %q", got)
	}
}

func TestAResumeIsBoundedByOneMebibyteToo(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withTail(100))
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(5, 0, "five"))
	second := r.breakAndReconnect("a", first, 2)
	big := strings.Repeat("x", 600<<10)
	second.Feed(lineAt(1, 0, big), lineAt(1, 1, big))
	r.waitClosed(second)
	r.waitOpens("a", 3)
	if got := r.kind.opened("a")[2]; got.Resume != nil {
		t.Fatalf("third opening %+v", got)
	}
}

func TestASourceWithoutTimestampsOpensWithItsTailAndSaysThereIsAGapWhenItReconnects(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withTail(100))
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, "no timestamp one", "no timestamp two")
	second := r.breakAndReconnect("a", first, 2)
	req := r.kind.opened("a")[1]
	if req.Resume != nil || req.TailLines != 100 {
		t.Fatalf("second opening %+v: with no timestamp there is nothing to resume from", req)
	}
	r.deliver("a", second, "tail line")
	got := r.rec.texts("a")
	if len(got) != 4 || !strings.Contains(got[2], "missing") || got[3] != "tail line" {
		t.Fatalf("lines %q", got)
	}
}

func TestAReselectedSourceResumesWhereItStopped(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start()
	r.waitState("b", StateStreaming)
	b := r.waitStreams("b", 1)
	r.deliver("b", b, lineAt(4, 0, "four"))
	r.updateSelection(SourceSelection{Rules: []SourceRule{{Text: "a"}}}, 0) // b is turned off
	r.waitClosed(b)
	r.updateSelection(DefaultSelection(), 0)
	r.waitOpens("b", 2)
	req := r.kind.opened("b")[1]
	if req.Resume == nil || !req.Resume.After.Equal(time.UnixMicro(micros(4, 0))) || req.Resume.SkipAt != 1 {
		t.Fatalf("resume %+v", req.Resume)
	}
}

// What the first opening asks for.

func TestTheFirstOpeningAsksForTheSourcesShareOfTheTailBudgetAndTheSessionsSince(t *testing.T) {
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		sources  int
		limit    int32
		budget   int64
		wantTail int64
	}{
		{"no budget", 4, 20, 0, 0},
		{"a share above the least", 4, 20, 1000, 250},
		{"the least is 50", 4, 20, 100, MinTailLines},
		{"the limit divides, not the selection", 8, 2, 1000, 500},
		{"a selection smaller than the limit", 2, 20, 1000, 500},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, manySources(c.sources))
			r.start(withLimit(c.limit), withTail(c.budget), withSince(since))
			r.waitOpens("s01", 1)
			req := r.kind.opened("s01")[0]
			if req.TailLines != c.wantTail {
				t.Errorf("tail %d, want %d", req.TailLines, c.wantTail)
			}
			if req.SinceTime == nil || !req.SinceTime.Equal(since) {
				t.Errorf("since %v, want %v", req.SinceTime, since)
			}
			if !req.Follow || req.Previous || req.Resume != nil || req.Source.ID != "s01" || req.Origin.ResourceID != "w1" {
				t.Errorf("request %+v", req)
			}
		})
	}
}

func TestPreviousAsksForThePreviousInstanceAndMarksItsLines(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withPrevious(), withFollow(false))
	r.waitOpens("a", 1)
	if req := r.kind.opened("a")[0]; !req.Previous || req.Follow {
		t.Fatalf("request %+v", req)
	}
	s := r.waitStreams("a", 1)
	r.deliver("a", s, "from the previous instance")
	if got := r.rec.allLines()[0]; got.Origin != LogLineOriginPrevious {
		t.Fatalf("line %+v", got)
	}
}

// The viewer writes the marker of a source that starts late itself, because it knows the replay
// block; the SDK writes none.
func TestASourceThatStartsAfterTheStartWritesNoLineOfItsOwn(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	a := r.waitStreams("a", 1)
	r.deliver("a", a, "a's line")
	a.End(nil)
	r.waitState("b", StateStreaming)
	b := r.waitStreams("b", 1)
	r.deliver("b", b, "b's line")
	if got, want := r.rec.texts("b"), []string{"b's line"}; !slices.Equal(got, want) {
		t.Fatalf("b's lines %q, want %q", got, want)
	}
	if got := r.rec.texts("a"); len(got) != 1 {
		t.Fatalf("a's lines %q", got)
	}
}

// A system line is placed by the viewer with the lines of its source. One that does not go ahead of
// a line carries the time the SDK wrote it, on the session's clock; one that does carries the
// timestamp of the line it goes ahead of.
func TestASystemLineCarriesTheTimeItWasWrittenUnlessItGoesAheadOfALine(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("f", 2)})
	r.kind.onOpen = failing(resourcev2.NewError("NOT_FOUND", "Gone."), "f")
	r.clock.Advance(90 * time.Minute) // not the starting time of the fake clock
	failedAt := r.clock.Now().UnixMicro()
	r.start()
	r.waitState("f", StateFailed)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(1, 0, "one"))
	second := r.breakAndReconnect("a", first, 2)
	// The line is read, and the second stream breaks, before the clock moves: the resumed line
	// is written ahead of the first line the opening delivers, when the clock says another time.
	second.Feed(lineAt(1, 0, "one"), lineAt(2, 0, "two"))
	second.End(errors.New("connection reset"))
	r.waitState("a", StateReconnecting)
	r.flushUntil("a", 3)
	r.waitLines("f", 1)

	want := map[string]int64{"f": failedAt, "a": micros(2, 0)}
	system := 0
	for _, l := range r.rec.allLines() {
		if l.Origin != LogLineOriginSystem {
			continue
		}
		system++
		if l.TS != want[l.Ref.ID] {
			t.Errorf("system line %q of %s is stamped %d, want %d", l.Text, l.Ref.ID, l.TS, want[l.Ref.ID])
		}
	}
	if system != 2 {
		t.Fatalf("%d system lines, want the failure of f and the resumption of a", system)
	}
}

// A connection that breaks in the middle of a line leaves the head of the line: it is not a
// line, and the resume gets the whole line from the stream again.
func TestAConnectionThatBreaksInTheMiddleOfALineDeliversTheWholeLineAfterTheResume(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(1, 0, "one"))
	first.FeedRaw([]byte(lineAt(2, 0, "hello wo"))) // no line break: the connection breaks here
	second := r.breakAndReconnect("a", first, 2)
	r.deliver("a", second, lineAt(1, 0, "one"), lineAt(2, 0, "hello world"), lineAt(3, 0, "three"))
	if got, want := r.rec.texts("a"), []string{"one", "resumed", "hello world", "three"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// The resumed line is written before the first line a resumed opening delivers, not when it opens.

func TestReconnectsThatDeliverNothingWriteNoResumedLineAndTheFirstThatDeliversWritesOne(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	s := r.waitStreams("a", 1)
	r.deliver("a", s, lineAt(2, 0, "two"))
	for opening := 2; opening <= 4; opening++ {
		s = r.breakAndReconnect("a", s, opening)
		r.waitState("a", StateStreaming)
	}
	r.advance(BatchDelay)
	runtime.Gosched()
	if got, want := r.rec.texts("a"), []string{"two"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q after three reconnects that delivered nothing, want %q", got, want)
	}
	s = r.breakAndReconnect("a", s, 5)
	r.deliver("a", s, lineAt(2, 0, "two"), lineAt(3, 0, "three"))
	if got, want := r.rec.texts("a"), []string{"two", "resumed", "three"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

func TestAResumedOpeningWhoseOnlyLinesWereDeliveredBeforeWritesNoResumedLine(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(2, 0, "two"))
	second := r.breakAndReconnect("a", first, 2)
	r.waitState("a", StateStreaming)
	second.Feed(lineAt(1, 0, "old"), lineAt(2, 0, "two"))
	third := r.breakAndReconnect("a", second, 3) // the lines of the second were read before it broke
	r.advance(BatchDelay)
	runtime.Gosched()
	if got, want := r.rec.texts("a"), []string{"two"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q: the second opening delivered nothing", got, want)
	}
	r.deliver("a", third, lineAt(2, 0, "two"), lineAt(3, 0, "three"))
	if got, want := r.rec.texts("a"), []string{"two", "resumed", "three"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}
