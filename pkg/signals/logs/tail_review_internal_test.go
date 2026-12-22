package logs

import (
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// lastLines is what a kind that honours TailLines gives: the last n lines of the text, all of them when n is 0.
func lastLines(text string, n int64) string {
	if n <= 0 {
		return text
	}
	all := strings.SplitAfter(text, "\n")
	if all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	if int64(len(all)) > n {
		all = all[int64(len(all))-n:]
	}
	return strings.Join(all, "")
}

// tailStats counts what a read asked of the provider.
type tailStats struct {
	resolves, opens atomic.Int64
}

// subjectService is a provider whose sources depend on the subject: texts is by the id of the subject, and then by the
// id of the source, and a source's stream is its text, cut to the lines that were asked for.
func subjectService(
	t *testing.T, clock Clock, texts map[string]map[string]string, stats *tailStats,
) *Service {
	t.Helper()
	l, err := NewService(ProviderOptions{
		Resources: map[string]Resource{"core/v1/Pod": {
			Resolve: func(_ context.Context, req ResolveRequest) (*ResolveResult, error) {
				stats.resolves.Add(1)
				var sources []LogSource
				for id := range texts[req.Origin.Subject.Reference.Address.ID] {
					sources = append(sources, pod(id, nil))
				}
				return &ResolveResult{Sources: sources}, nil
			},
			Dimensions: podDims,
		}},
		Kinds: map[string]Kind{"pod": {Open: func(_ context.Context, req OpenRequest) (io.ReadCloser, error) {
			stats.opens.Add(1)
			text := texts[req.Origin.Subject.Reference.Address.ID][req.Source.ID]
			return io.NopCloser(strings.NewReader(lastLines(text, req.TailLines))), nil
		}}},
		Clock: clock,
	})
	require.NoError(t, err)
	return l
}

func subjectsQuery(limit int, cursor string, names ...string) signals.QueryRequest {
	req := rowsQuery(limit, signals.OrderNewestFirst, cursor)
	req.Subjects = nil
	for _, name := range names {
		req.Subjects = append(req.Subjects, signals.QuerySubject{PluginID: "p", Subject: podSubject(name)})
	}
	return req
}

// sourceOf says which subject, and which source id, a row of a logs frame is about.
func rowOrigins(t *testing.T, f *signals.Frame) []string {
	t.Helper()
	var field *signals.Field
	for i := range f.Fields {
		if f.Fields[i].Name == "source" {
			field = &f.Fields[i]
		}
	}
	require.NotNil(t, field)
	var out []string
	for row := range f.Rows {
		var entry *signals.SourceEntry
		for i := range f.Meta.Sources {
			if f.Meta.Sources[i].N == field.Refs[row] {
				entry = &f.Meta.Sources[i]
			}
		}
		require.NotNil(t, entry)
		var subject string
		for i := range f.Meta.Subjects {
			if f.Meta.Subjects[i].N == entry.Subject {
				subject = f.Meta.Subjects[i].Subject.Reference.Address.ID
			}
		}
		out = append(out, subject+"/"+entry.ID)
	}
	return out
}

// The id of a source is unique in its subject only: two subjects that both list "main" have two sources, and the lines
// of each are about their own.
func TestARowsReadKeepsTheSourcesOfTwoSubjectsThatShareAnId(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := &tailStats{}
		l := subjectService(t, newFakeClock(), map[string]map[string]string{
			"web-1": {"main": ts(1, "web-1 a") + ts(3, "web-1 b") + ts(5, "web-1 tie")},
			"web-2": {"main": ts(2, "web-2 a") + ts(4, "web-2 b") + ts(5, "web-2 tie")},
		}, stats)
		resp, err := l.Query(t.Context(), subjectsQuery(100, "", "web-1", "web-2"))
		require.NoError(t, err)
		require.NoError(t, resp.Validate())
		f := &resp.Frames[0]
		require.Len(t, f.Meta.Sources, 2, "a source for each subject, though the id is one")
		bodies := bodiesOf(resp)
		origins := rowOrigins(t, f)
		require.Len(t, bodies, 6)
		for i := range bodies {
			require.True(t, strings.HasPrefix(bodies[i], strings.SplitN(origins[i], "/", 2)[0]),
				"%q is about %q", bodies[i], origins[i])
		}

		// Two lines at the same time, of sources with the same id, are told apart by their subject: paging does not
		// repeat one or skip the other.
		var paged []string
		cursor := ""
		for range 6 {
			page, pageErr := l.Query(t.Context(), subjectsQuery(1, cursor, "web-1", "web-2"))
			require.NoError(t, pageErr)
			paged = append(paged, bodiesOf(page)...)
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
		require.Equal(t, bodies, paged)
	})
}

// A read reads at most maxTailSources sources in all, and calls at most that many resolvers to find them, whatever the
// number of its subjects, and says that it is not all.
func TestARowsReadHasOneCapForItsSourcesAndItsResolverCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := &tailStats{}
		texts := map[string]map[string]string{}
		var names []string
		for i := range 2 * maxTailSources {
			name := "web-" + strconv.Itoa(i)
			names = append(names, name)
			texts[name] = map[string]string{"main": ts(i+1, name)}
		}
		l := subjectService(t, newFakeClock(), texts, stats)
		resp, err := l.Query(t.Context(), subjectsQuery(100, "", names...))
		require.NoError(t, err)
		require.NoError(t, resp.Validate())
		require.Equal(t, int64(maxTailSources), stats.resolves.Load())
		require.Equal(t, int64(maxTailSources), stats.opens.Load())
		require.Contains(t, resp.Frames[0].Meta.Truncated.Causes, signals.CauseBudget)
	})
}

// A source that gives all the lines that a read asked for has older lines beyond them, and the read says so.
func TestARowsReadOfAFullSourceHasOlderPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := &tailStats{}
		l := subjectService(t, newFakeClock(), map[string]map[string]string{"web": {"main": lines("m", 1, 25)}}, stats)
		var all []string
		cursor := ""
		for range 4 {
			page, err := l.Query(t.Context(), subjectsQuery(10, cursor, "web"))
			require.NoError(t, err)
			require.NoError(t, page.Validate())
			all = append(all, bodiesOf(page)...)
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
		require.Len(t, all, 25, "every line is reachable in pages")
		require.Equal(t, "m 25", all[0])
		require.Equal(t, "m 1", all[24])
		require.Empty(t, cursor)
	})
}

// A window that is in the past is looked for in the lines that the read can see, and when the lines that it can see end
// before the window does, the frame says that it is not all.
func TestARowsReadOfAWindowInThePastSaysWhenItCouldNotLookFarEnough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := &tailStats{}
		long := lines("m", 1, tailScanLines+2000)
		l := subjectService(t, newFakeClock(), map[string]map[string]string{"web": {"main": long}}, stats)
		req := subjectsQuery(10, "", "web")
		req.Window.Rows.Until = 5
		resp, err := l.Query(t.Context(), req)
		require.NoError(t, err)
		require.NoError(t, resp.Validate())
		require.Empty(t, bodiesOf(resp))
		require.Contains(t, resp.Frames[0].Meta.Truncated.Causes, signals.CauseBudget, "an empty answer that says why")

		short := subjectService(t, newFakeClock(), map[string]map[string]string{"web": {"main": lines("m", 1, 50)}}, stats)
		resp, err = short.Query(t.Context(), req)
		require.NoError(t, err)
		require.Equal(t, []string{"m 5", "m 4", "m 3", "m 2", "m 1"}, bodiesOf(resp), "the window of a short log")
		require.False(t, resp.Frames[0].Meta.Truncated.Truncated)
	})
}

// A cursor is for the query that issued it, and for a place in it: another query, or a place that is not one, is
// refused, and the id of a source of the largest size does not make the cursor larger.
func TestACursorIsBoundToItsQueryAndItsPlaceAndIsCompact(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := &tailStats{}
		id := strings.Repeat("x", signals.MaxSourceIDBytes)
		l := subjectService(t, newFakeClock(), map[string]map[string]string{
			"web": {id: lines("m", 1, 30)}, "db": {"main": lines("d", 1, 5)},
		}, stats)
		first, err := l.Query(t.Context(), subjectsQuery(10, "", "web"))
		require.NoError(t, err)
		require.NoError(t, first.Validate(), "a source with the longest id is a valid answer")
		require.NotEmpty(t, first.NextCursor)
		require.LessOrEqual(t, len(first.NextCursor), signals.MaxCursorBytes)

		other := map[string]signals.QueryRequest{
			"a different limit":   subjectsQuery(11, first.NextCursor, "web"),
			"different subjects":  subjectsQuery(10, first.NextCursor, "web", "db"),
			"a different subject": subjectsQuery(10, first.NextCursor, "db"),
		}
		window := subjectsQuery(10, first.NextCursor, "web")
		window.Window.Rows.Until = 20
		other["a different window"] = window
		for name, req := range other {
			_, err = l.Query(t.Context(), req)
			var refusal *signals.Error
			require.ErrorAs(t, err, &refusal, name)
			require.Equal(t, signals.RuleCursor, refusal.Rule, name)
		}

		query := subjectsQuery(10, "", "web")
		forged := encodeTailCursor(queryDigest(&query), &tailRow{time: 1, key: digest{7}, seq: 1})
		_, err = l.Query(t.Context(), subjectsQuery(10, forged, "web"))
		require.Error(t, err, "a place in a source that the read does not have")

		next, err := l.Query(t.Context(), subjectsQuery(10, first.NextCursor, "web"))
		require.NoError(t, err, "the same query takes its own cursor")
		require.Len(t, bodiesOf(next), 10)
	})
}

// slowSource is a kind whose stream does not end when it is closed: Read waits for release, then gives its lines.
type slowSource struct {
	release chan struct{}
	text    string
	once    sync.Once
	rd      *strings.Reader
}

func (s *slowSource) Read(b []byte) (int, error) {
	<-s.release
	s.once.Do(func() { s.rd = strings.NewReader(s.text) })
	return s.rd.Read(b)
}

func (s *slowSource) Close() error { return nil }

// A read that reaches its deadline answers when every reader has stopped, and not before: a reader that is still
// writing to the rows would race with the answer. The answer says that it is not all.
func TestARowsReadAnswersAtItsDeadlineOnlyOnceItsReadersHaveStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newFakeClock()
		release := make(chan struct{})
		l, err := NewService(ProviderOptions{
			Resources: map[string]Resource{"core/v1/Pod": {
				Resolve: func(context.Context, ResolveRequest) (*ResolveResult, error) {
					return &ResolveResult{Sources: []LogSource{pod("a", nil), pod("b", nil)}}, nil
				},
				Dimensions: podDims,
			}},
			Kinds: map[string]Kind{"pod": {Open: func(_ context.Context, req OpenRequest) (io.ReadCloser, error) {
				if req.Source.ID == "a" {
					return io.NopCloser(strings.NewReader(lines("a", 1, 3))), nil
				}
				return &slowSource{release: release, text: lines("b", 10, 20)}, nil
			}}},
			Clock: clock,
		})
		require.NoError(t, err)
		done := make(chan signals.QueryResponse, 1)
		go func() {
			resp, queryErr := l.Query(t.Context(), rowsQuery(100, signals.OrderNewestFirst, ""))
			if queryErr == nil {
				done <- resp
			}
		}()
		synctest.Wait()
		clock.Advance(5 * time.Second)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the read answered while a reader was still running")
		default:
		}
		close(release)
		synctest.Wait()
		select {
		case resp := <-done:
			require.NoError(t, resp.Validate())
			require.Contains(t, resp.Frames[0].Meta.Truncated.Causes, signals.CauseBudget)
		default:
			t.Fatal("the read did not answer once its readers had stopped")
		}
		require.Zero(t, l.scheduled.Load())
	})
}

// failingSource gives its lines and then fails.
type failingSource struct{ rd *strings.Reader }

func (f *failingSource) Read(b []byte) (int, error) {
	n, err := f.rd.Read(b)
	if errors.Is(err, io.EOF) {
		return n, errors.New("the stream broke")
	}
	return n, err
}

func (f *failingSource) Close() error { return nil }

// A source that fails on the way, or that cannot be opened, does not make a short answer that looks whole.
func TestARowsReadWithAFailingSourceSaysThatItIsNotAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for name, open := range map[string]func() (io.ReadCloser, error){
			"fails on the way": func() (io.ReadCloser, error) {
				return &failingSource{rd: strings.NewReader(lines("b", 1, 2))}, nil
			},
			"cannot be opened": func() (io.ReadCloser, error) { return nil, errors.New("no") },
			"panics":           func() (io.ReadCloser, error) { panic("boom") },
		} {
			l, err := NewService(ProviderOptions{
				Resources: map[string]Resource{"core/v1/Pod": {
					Resolve: func(context.Context, ResolveRequest) (*ResolveResult, error) {
						return &ResolveResult{Sources: []LogSource{pod("a", nil), pod("b", nil)}}, nil
					},
					Dimensions: podDims,
				}},
				Kinds: map[string]Kind{"pod": {Open: func(_ context.Context, req OpenRequest) (io.ReadCloser, error) {
					if req.Source.ID == "a" {
						return io.NopCloser(strings.NewReader(lines("a", 3, 4))), nil
					}
					return open()
				}}},
			})
			require.NoError(t, err)
			resp, err := l.Query(t.Context(), rowsQuery(100, signals.OrderOldestFirst, ""))
			require.NoError(t, err, name)
			require.NoError(t, resp.Validate(), name)
			require.Contains(t, resp.Frames[0].Meta.Truncated.Causes, signals.CauseBudget, name)
			require.True(t, slices.Contains(bodiesOf(resp), "a 4"), name)
		}
	})
}
