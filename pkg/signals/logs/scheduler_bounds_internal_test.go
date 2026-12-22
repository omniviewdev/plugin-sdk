package logs

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

type openFunc = func(context.Context, StreamRequest) (io.ReadCloser, error)

// subjectSource is a source of the subject that def defines, or, when def is nil, of one that another source defined.
func subjectSource(ref SourceRef, id string, subject SubjectRef, def *NewSubject, open openFunc) Source {
	return Source{
		Ref: ref, ID: id, Open: open,
		ReplayCount: func(context.Context, StreamRequest) (int64, error) { return 0, nil },
		Intro:       Introduction{Source: ref, ID: id, Subject: subject, NewSubject: def},
	}
}

func lineOpen(text string) openFunc {
	return func(context.Context, StreamRequest) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(text)), nil
	}
}

// inLoop runs fn in the goroutine of the scheduler, which owns what fn reads.
func inLoop(t *testing.T, s *Scheduler, fn func()) {
	t.Helper()
	require.NoError(t, s.call(t.Context(), func() error { fn(); return nil }))
}

// The output of a session is bounded whatever the sink does: the lifecycle lines and the reports that a source makes
// while the sink takes nothing do not pile up, and what was held back goes when the output drains, as the latest state.
func TestAStalledSinkHoldsAFixedBoundOfOutputThroughManyReconnects(t *testing.T) {
	var opens atomic.Int64
	for name, open := range map[string]openFunc{
		"opens that fail": func(context.Context, StreamRequest) (io.ReadCloser, error) {
			opens.Add(1)
			return nil, errTransient
		},
		"streams that fail as they open": func(context.Context, StreamRequest) (io.ReadCloser, error) {
			opens.Add(1)
			return io.NopCloser(iotest.ErrReader(errTransient)), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			opens.Store(0)
			synctest.Test(t, func(t *testing.T) {
				r := startSched(t)
				r.sink.holdAll()
				def := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
				require.NoError(t, r.s.Add(t.Context(), subjectSource(1, "a", 1, def, open)))
				require.NoError(t, r.s.Want(t.Context(), 1, true, false))
				synctest.Wait()
				requireBounded := func() {
					require.LessOrEqual(t, r.s.outLen(), maxQueuedOutput+2)
					require.LessOrEqual(t, r.s.outBytes(), maxQueuedOutputBytes+signals.MaxBatchBytes)
					var marks int
					inLoop(t, r.s, func() { marks = r.s.pendingMarks })
					require.LessOrEqual(t, marks, maxPendingMarks)
				}
				for i := range 10_000 {
					r.clock.Advance(ReconnectMaxDelay + StartInterval)
					synctest.Wait()
					if i%1000 == 999 {
						requireBounded()
					}
				}
				requireBounded()
				require.GreaterOrEqual(t, opens.Load(), int64(10_000), "the source reconnected every time")

				before := len(r.sink.states("a"))
				r.sink.release()
				synctest.Wait()
				states := r.sink.states("a")
				require.Greater(t, len(states), before, "what was held back goes when the output drains, unwoken")
				var now signals.SourceState
				inLoop(t, r.s, func() { info, _ := r.s.eng.info(1); now = info.state })
				require.Equal(t, now, states[len(states)-1], "and it is the latest state")
				r.sink.mu.Lock()
				events := len(r.sink.events)
				r.sink.mu.Unlock()
				require.Less(t, events, 4*maxQueuedOutput, "10,000 reconnects are not 10,000 reports")
				require.ErrorIs(t, r.stop(), context.Canceled)
			})
		})
	}
}

// A control call that comes after the loop has ended returns at once, and does not wait for the sender: the terminal
// report may itself wait for such a call.
func TestACallAfterTheLoopEndedDoesNotWaitForTheSenderOfTheLastReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newSink(t)
		s, err := New(Config{Sink: sink, Clock: newFakeClock(), Jitter: identity, Limit: 2, Ceiling: 2})
		require.NoError(t, err)
		var late []error
		sink.onReport = func(ev signals.SessionEvent) error {
			if ev.Kind == signals.SessionEnded {
				late = append(late,
					s.Finish(context.Background()),
					s.Want(context.Background(), 1, true, false),
					s.Remove(context.Background(), 1),
					s.SetLimit(context.Background(), 1),
					s.Add(context.Background(), Source{Ref: 7}))
			}
			return nil
		}
		done := make(chan error, 1)
		go func() { done <- s.Run(t.Context()) }()
		synctest.Wait()
		def := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
		require.NoError(t, s.Add(t.Context(), subjectSource(1, "a", 1, def, lineOpen(ts(1, "x")))))
		require.NoError(t, s.Want(t.Context(), 1, true, false))
		require.NoError(t, s.Finish(t.Context()))
		synctest.Wait()
		select {
		case ended := <-done:
			require.NoError(t, ended)
		default:
			t.Fatal("the session did not end")
		}
		require.Len(t, late, 5)
		for _, err := range late {
			require.ErrorIs(t, err, ErrSchedulerEnded)
		}
	})
}

// Every wait of a call honours the context of the call, and a call whose context ended does not run.
func TestACallThatIsCancelledWhileItWaitsForTheLoopReturnsAndDoesNotRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		parked, unpark := make(chan struct{}), make(chan struct{})
		go func() {
			_ = r.s.call(t.Context(), func() error {
				close(parked)
				<-unpark
				return nil
			})
		}()
		<-parked
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() { result <- r.s.Finish(ctx) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-result:
			require.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("the call went on waiting after its context ended")
		}
		close(unpark)
		synctest.Wait()
		var sealed bool
		inLoop(t, r.s, func() { sealed = r.s.eng.sealed })
		require.False(t, sealed, "a call that returned an error did not take effect")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// Run returns the failure of what it was sending when the session ended, and not nil.
func TestRunReturnsTheFailureOfTheFinalFrameOrTheFinalReport(t *testing.T) {
	boom := errors.New("the transport failed")
	for name, setup := range map[string]func(*recordSink){
		"the final report": func(s *recordSink) {
			s.onReport = func(ev signals.SessionEvent) error {
				if ev.Kind == signals.SessionEnded {
					return boom
				}
				return nil
			}
		},
		"a frame that is sent after the loop has ended": func(s *recordSink) {
			s.hold()
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sink := newSink(t)
				setup(sink)
				s, err := New(Config{Sink: sink, Clock: newFakeClock(), Jitter: identity, Limit: 2, Ceiling: 2})
				require.NoError(t, err)
				done := make(chan error, 1)
				go func() { done <- s.Run(t.Context()) }()
				def := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
				require.NoError(t, s.Add(t.Context(), subjectSource(1, "a", 1, def, lineOpen(ts(1, "x")))))
				require.NoError(t, s.Want(t.Context(), 1, true, false))
				require.NoError(t, s.Finish(t.Context()))
				synctest.Wait()
				if name != "the final report" {
					select {
					case <-done: //nolint:errcheck // Only that it has not returned is asked.
						t.Fatal("it ended before its frame was sent")
					default:
					}
					sink.mu.Lock()
					sink.sendErr = boom
					sink.mu.Unlock()
					sink.release()
					synctest.Wait()
				}
				select {
				case ended := <-done:
					require.ErrorIs(t, ended, boom)
				default:
					t.Fatal("Run has not returned")
				}
			})
		})
	}
}

// Sources that share a subject do not depend on which of them reaches a frame first.
func TestSourcesOfOneSubjectDoNotDependOnWhichOfThemArrivesFirst(t *testing.T) {
	for name, order := range map[string][]int{"the source that defines it first": {0, 1}, "the other first": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := startSched(t)
				def := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
				opens := []*opener{{}, {}}
				require.NoError(t, r.s.Add(t.Context(), subjectSource(1, "a", 1, def, opens[0].open)))
				require.NoError(t, r.s.Add(t.Context(), subjectSource(2, "b", 1, nil, opens[1].open)))
				require.NoError(t, r.s.Want(t.Context(), 1, true, false))
				require.NoError(t, r.s.Want(t.Context(), 2, true, false))
				synctest.Wait()
				for _, i := range order {
					opens[i].stream(0).write(ts(i+1, "line of "+strconv.Itoa(i)))
					synctest.Wait()
					r.clock.Advance(signals.BatchDelay)
					synctest.Wait()
				}
				require.ElementsMatch(t, []string{"line of 0", "line of 1"}, r.sink.bodies())
				subjects, sources := r.sink.tableEntries()
				require.Equal(t, 1, subjects, "one subject")
				require.Equal(t, 2, sources)
				require.ErrorIs(t, r.stop(), context.Canceled, "the session ran to its end")
			})
		})
	}
}

func TestASubjectIsDefinedAtAddOrIsRefusedThere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		pod := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
		other := &NewSubject{PluginID: "p", Subject: podSubject("other")}
		require.ErrorIs(t, r.s.Add(t.Context(), subjectSource(1, "a", 1, nil, nil)), ErrUnknownSubject,
			"no source defined it")
		require.NoError(t, r.s.Add(t.Context(), subjectSource(1, "a", 1, pod, nil)), "the refused source held nothing")
		require.NoError(t, r.s.Add(t.Context(), subjectSource(2, "b", 1, nil, nil)), "it is defined now")
		same := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
		require.NoError(t, r.s.Add(t.Context(), subjectSource(3, "c", 1, same, nil)), "the same definition again")
		require.ErrorIs(t, r.s.Add(t.Context(), subjectSource(4, "d", 1, other, nil)), ErrSubjectConflict)
		require.NoError(t, r.s.Add(t.Context(), subjectSource(4, "d", 2, other, nil)), "the refused source held nothing")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// A source that is removed is retired after its lines, and a subject after the last source that names it.
func TestARemovedSourceIsRetiredAfterItsLinesAndASharedSubjectAfterItsLastSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		def := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
		oa, ob := &opener{}, &opener{}
		require.NoError(t, r.s.Add(t.Context(), subjectSource(1, "a", 1, def, oa.open)))
		require.NoError(t, r.s.Add(t.Context(), subjectSource(2, "b", 1, nil, ob.open)))
		require.NoError(t, r.s.Want(t.Context(), 1, true, false))
		require.NoError(t, r.s.Want(t.Context(), 2, true, false))
		synctest.Wait()
		oa.stream(0).write(ts(1, "a"))
		ob.stream(0).write(ts(2, "b"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Equal(t, []string{"frame"}, orderOf(r.sink, "frame", string(signals.SessionRetired)))

		oa.stream(0).write(ts(3, "a again"))
		synctest.Wait()
		require.NoError(t, r.s.Remove(t.Context(), 1))
		synctest.Wait()
		require.Equal(t, []string{"frame", "frame", "retired"}, orderOf(r.sink, "frame", string(signals.SessionRetired)),
			"the lines of a source go before its retirement, though their batch had not been taken yet")
		first := r.sink.retirements()
		require.Len(t, first, 1)
		require.Len(t, first[0].Sources, 1)
		require.Empty(t, first[0].Subjects, "another source still names the subject")

		require.NoError(t, r.s.Remove(t.Context(), 2))
		synctest.Wait()
		all := r.sink.retirements()
		require.Len(t, all, 2)
		require.Len(t, all[1].Sources, 1)
		require.Len(t, all[1].Subjects, 1, "the last source of the subject takes it along")
		subjects, sources := r.sink.tableEntries()
		require.Zero(t, subjects+sources)
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

func orderOf(s *recordSink, keep ...string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, what := range s.order {
		for _, k := range keep {
			if what == k {
				out = append(out, what)
			}
		}
	}
	return out
}

// Source churn does not grow the tables of the session: a source that was removed is retired, and the numbering of the
// scheduler goes with it.
func TestSourceChurnHoldsTheTablesOfTheSessionToABound(t *testing.T) {
	const churn = 100_000
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		for i := 1; i <= churn; i++ {
			ref, id := SourceRef(i), strconv.Itoa(i)
			def := &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id)}
			require.NoError(t, r.s.Add(t.Context(), subjectSource(ref, id, SubjectRef(ref), def, lineOpen(ts(1, "x")))), id)
			require.NoError(t, r.s.Want(t.Context(), ref, true, false))
			r.clock.Advance(StartInterval) // the opening pace: one source in 100 ms, after the first ten
			synctest.Wait()
			require.NoError(t, r.s.Remove(t.Context(), ref))
			synctest.Wait()
			if i%10_000 == 0 {
				subjects, sources := r.sink.tableEntries()
				require.LessOrEqual(t, subjects+sources, 2, "after %d sources", i)
			}
		}
		require.Equal(t, churn, int(r.sink.introduced.Load()), "every source reached a frame")
		require.ErrorIs(t, r.stop(), context.Canceled, "no frame was refused for the size of the tables")
		require.Empty(t, r.s.num.sources)
		require.Empty(t, r.s.num.subjects)
	})
}

// Behind a sink that takes nothing the retirements wait, and the session stops taking sources at the size of its
// tables instead of queueing for ever; once the sink takes them the room is back.
func TestChurnBehindAStalledSinkIsRefusedAtTheSizeOfTheTables(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.holdAll()
		refused := -1
		for i := 1; i <= MaxSources+10; i++ {
			ref, id := SourceRef(i), strconv.Itoa(i)
			def := &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id)}
			src := subjectSource(ref, id, SubjectRef(ref), def, lineOpen(ts(1, "x")))
			src.ReplayCount = nil // no report of having caught up waits for the output
			err := r.s.Add(t.Context(), src)
			if err != nil {
				require.ErrorIs(t, err, ErrTooManySources)
				refused = i
				break
			}
			require.NoError(t, r.s.Want(t.Context(), ref, true, false))
			r.clock.Advance(StartInterval)
			synctest.Wait()
			require.NoError(t, r.s.Remove(t.Context(), ref))
		}
		require.NotEqual(t, -1, refused, "the sources that were removed and not retired count against the tables")
		require.LessOrEqual(t, refused, MaxSources+1)
		r.sink.release()
		synctest.Wait()
		def := &NewSubject{PluginID: "p", Subject: podSubject("pod-again")}
		require.NoError(t, r.s.Add(t.Context(), subjectSource(SourceRef(MaxSources+100), "again", 1, def, nil)))
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// A point that the host gives back that is earlier than the time that the session reads from is refused: it would let
// older lines through.
func TestAResumePointBeforeTheRequestedStartIsRefused(t *testing.T) {
	since := epoch
	point := func(after int64) []ResumePoint { return []ResumePoint{{ID: "a", After: after, SkipAt: 1}} }
	for name, tc := range map[string]struct {
		since   *time.Time
		after   int64
		refused bool
	}{
		"a microsecond before": {&since, since.UnixMicro() - 1, true},
		"long before":          {&since, 1, true},
		"at the start":         {&since, since.UnixMicro(), false},
		"after it":             {&since, since.UnixMicro() + 1, false},
		"no start requested":   {nil, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(Config{Sink: newSink(t), SinceTime: tc.since, Resume: point(tc.after)})
			if !tc.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrResumeBeforeStart)
			require.NotContains(t, err.Error(), strconv.FormatInt(tc.after, 10))
		})
	}
}
