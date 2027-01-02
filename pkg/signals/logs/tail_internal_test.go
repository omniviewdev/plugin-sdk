package logs

import (
	"context"
	"io"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// tailService is a provider whose sources are given as text: each source's stream is its text.
func tailService(t *testing.T, clock Clock, texts map[string]string, extra ...LogSource) *Service {
	t.Helper()
	var sources []LogSource
	for id := range texts {
		sources = append(sources, pod(id, map[string]string{"namespace": "ns"}))
	}
	sources = append(sources, extra...)
	l, err := NewService(ProviderOptions{
		Resources: map[string]Resource{"core/v1/Pod": {
			Resolve: func(context.Context, ResolveRequest) (*ResolveResult, error) {
				return &ResolveResult{Sources: sources}, nil
			},
			Dimensions: podDims,
		}},
		Kinds: map[string]Kind{"pod": {Open: func(ctx context.Context, req OpenRequest) (io.ReadCloser, error) {
			text, ok := texts[req.Source.ID]
			if !ok {
				<-ctx.Done() // a source that does not answer
				return nil, ctx.Err()
			}
			return io.NopCloser(strings.NewReader(text)), nil
		}}},
		Clock: clock,
	})
	require.NoError(t, err)
	return l
}

func rowsQuery(limit int, order signals.Order, cursor string) signals.QueryRequest {
	return signals.QueryRequest{
		Connection: "prod", Subjects: []signals.QuerySubject{podOrigin()}, Signals: []string{"pod.logs"},
		Window:   signals.ReadWindow{Rows: &signals.RowsRead{Limit: limit, Order: order, Cursor: cursor}},
		Deadline: 5 * time.Second,
	}
}

func bodiesOf(resp signals.QueryResponse) []string {
	var out []string
	for i := range resp.Frames {
		f := &resp.Frames[i]
		for row := range f.Rows {
			out = append(out, string(f.Fields[1].Bytes(row)))
		}
	}
	return out
}

func lines(source string, from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		b.WriteString(ts(i, source+" "+strconv.Itoa(i)))
	}
	return b.String()
}

func TestARowsReadReturnsTheNewestLinesAcrossSources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := tailService(t, newFakeClock(), map[string]string{
			"a": lines("a", 1, 10) + lines("a", 21, 22), "b": lines("b", 11, 15), "c": lines("c", 16, 20),
		})
		resp, err := l.Query(t.Context(), rowsQuery(6, signals.OrderNewestFirst, ""))
		require.NoError(t, err)
		require.NoError(t, resp.Validate())
		require.Equal(t, []string{"a 22", "a 21", "c 20", "c 19", "c 18", "c 17"}, bodiesOf(resp), "newest first")
		require.Len(t, resp.Frames, 1, "in one logs frame")
		require.NotEmpty(t, resp.NextCursor)
		require.Equal(t, 0, int(l.scheduled.Load()))

		oldest, err := l.Query(t.Context(), rowsQuery(6, signals.OrderOldestFirst, ""))
		require.NoError(t, err)
		require.NoError(t, oldest.Validate())
		require.Equal(t, []string{"c 17", "c 18", "c 19", "c 20", "a 21", "a 22"}, bodiesOf(oldest))

		next, err := l.Query(t.Context(), rowsQuery(6, signals.OrderNewestFirst, resp.NextCursor))
		require.NoError(t, err)
		require.NoError(t, next.Validate())
		require.Equal(t, []string{"c 16", "b 15", "b 14", "b 13", "b 12", "b 11"}, bodiesOf(next), "the next older rows")
		third, err := l.Query(t.Context(), rowsQuery(6, signals.OrderNewestFirst, next.NextCursor))
		require.NoError(t, err)
		require.Equal(t, []string{"a 10", "a 9", "a 8", "a 7", "a 6", "a 5"}, bodiesOf(third))
		last, err := l.Query(t.Context(), rowsQuery(6, signals.OrderNewestFirst, third.NextCursor))
		require.NoError(t, err)
		require.Equal(t, []string{"a 4", "a 3", "a 2", "a 1"}, bodiesOf(last))
		require.Empty(t, last.NextCursor)
	})
}

func TestARowsReadHonoursItsSpanAndTheBodyRule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hostile := ts(30, "clip \x1b]52;c;c2VjcmV0\x07 and \x1b[8mhidden")
		l := tailService(t, newFakeClock(), map[string]string{"a": lines("a", 1, 5) + hostile})
		req := rowsQuery(100, signals.OrderOldestFirst, "")
		req.Window.Rows.Since, req.Window.Rows.Until = 3, 30
		resp, err := l.Query(t.Context(), req)
		require.NoError(t, err)
		require.NoError(t, resp.Validate(), "what the rule makes of a body is what a frame accepts")
		got := bodiesOf(resp)
		require.Equal(t, []string{"a 3", "a 4", "a 5"}, got[:3])
		require.Len(t, got, 4)
		require.NotContains(t, got[3], "\x1b")
		require.Contains(t, got[3], "\uFFFD")
		require.Contains(t, resp.Frames[0].Meta.Truncated.Causes, signals.CauseUTF8)
	})
}

func TestARowsReadIsBoundedInBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		big := strings.Repeat("x", 900<<10)
		var text strings.Builder
		for i := 1; i <= 8; i++ {
			text.WriteString(ts(i, big))
		}
		l := tailService(t, newFakeClock(), map[string]string{"a": text.String(), "b": text.String()})
		resp, err := l.Query(t.Context(), rowsQuery(signals.MaxRows, signals.OrderNewestFirst, ""))
		require.NoError(t, err)
		require.NoError(t, resp.Validate())
		total := 0
		for _, b := range bodiesOf(resp) {
			total += len(b)
		}
		require.LessOrEqual(t, total, tailBodyBytes)
		require.NotEmpty(t, resp.NextCursor, "what did not fit is for the next page")
	})
}

func TestARowsReadRefusesWhatIsNotOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := tailService(t, newFakeClock(), map[string]string{"a": lines("a", 1, 3)})
		current := rowsQuery(10, signals.OrderNewestFirst, "")
		current.Window = signals.ReadWindow{Current: &signals.CurrentRead{At: 1}}
		_, err := l.Query(t.Context(), current)
		require.Equal(t, signals.FailUnsupported, signals.ProviderErrorKindOf(err))

		other := rowsQuery(10, signals.OrderNewestFirst, "")
		other.Subjects[0].Subject.Reference.Address.Type = "apps/v1/Nothing"
		_, err = l.Query(t.Context(), other)
		require.Equal(t, signals.FailUnsupported, signals.ProviderErrorKindOf(err), "a resource with no logs")

		for name, cursor := range map[string]string{
			"not base64": "!!! secret-token", "garbage": "AQ", "too long": strings.Repeat("A", signals.MaxCursorBytes+1),
		} {
			_, err = l.Query(t.Context(), rowsQuery(10, signals.OrderNewestFirst, cursor))
			require.Error(t, err, name)
			require.NotContains(t, err.Error(), "secret-token", name)
		}
	})
}

func TestARowsReadEndsWithItsContextAndLeavesNothingRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := tailService(t, newFakeClock(), map[string]string{"a": lines("a", 1, 3)}, pod("silent", nil))
		ctx, cancel := context.WithCancelCause(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := l.Query(ctx, rowsQuery(10, signals.OrderNewestFirst, ""))
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("the read ended before its context did, though a source does not answer: %v", err)
		default:
		}
		cancel(context.Canceled)
		synctest.Wait()
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("the read did not end with its context")
		}
		require.Zero(t, l.scheduled.Load())
	})
}

func TestARowsReadAnswersWithWhatItHasAtItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newFakeClock()
		l := tailService(t, clock, map[string]string{"a": lines("a", 1, 3)}, pod("silent", nil))
		type answer struct {
			resp signals.QueryResponse
			err  error
		}
		done := make(chan answer, 1)
		go func() {
			resp, err := l.Query(t.Context(), rowsQuery(10, signals.OrderNewestFirst, ""))
			done <- answer{resp, err}
		}()
		synctest.Wait()
		clock.Advance(5 * time.Second)
		synctest.Wait()
		select {
		case got := <-done:
			require.NoError(t, got.err)
			resp := got.resp
			require.NoError(t, resp.Validate())
			require.Equal(t, []string{"a 3", "a 2", "a 1"}, bodiesOf(resp))
			require.Contains(t, resp.Frames[0].Meta.Truncated.Causes, signals.CauseBudget, "the frame says that it is not all")
		default:
			t.Fatal("the read did not answer at its deadline")
		}
		require.Zero(t, l.scheduled.Load())
	})
}

func TestARowsReadReadsOnlyTheSourcesThatItSelects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		byDefault := pod("main", map[string]string{"namespace": "ns", "container": "app"})
		byDefault.Default = true
		l := tailService(t, newFakeClock(), map[string]string{
			"a": lines("a", 1, 2), "b": lines("b", 3, 4), "main": lines("main", 5, 6),
		}, byDefault)
		read := func(selection *signals.Selection, cursor string) signals.QueryResponse {
			request := rowsQuery(1, signals.OrderNewestFirst, cursor)
			request.Window.Rows.Selection = selection
			if cursor == "" {
				request.Window.Rows.Limit = 10
			}
			resp, err := l.Query(t.Context(), request)
			require.NoError(t, err)
			require.NoError(t, resp.Validate())
			return resp
		}
		require.Empty(t, bodiesOf(read(&signals.Selection{}, "")), "a selection of nothing is not the default rule")
		require.Equal(t, []string{"b 4", "b 3"}, bodiesOf(read(&signals.Selection{Include: []string{"b"}}, "")))
		where := []signals.DimensionFilter{{Key: "namespace", Values: []string{"ns"}}}
		all := signals.Selection{Rules: []signals.SourceRule{{Where: where}}, Exclude: []string{"main"}}
		require.Equal(t, []string{"b 4", "b 3", "a 2", "a 1"}, bodiesOf(read(&all, "")))

		all.Limit = 1
		limited := read(&all, "")
		require.Equal(t, []string{"a 2", "a 1"}, bodiesOf(limited), "the first source alone")
		require.True(t, limited.Frames[0].Meta.Truncated.Truncated, "and the answer says that it is not all")
	})
}

func TestACursorIsOfTheSelectionThatItWasMadeWith(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := tailService(t, newFakeClock(), map[string]string{"a": lines("a", 1, 3), "b": lines("b", 4, 6)})
		request := rowsQuery(1, signals.OrderNewestFirst, "")
		request.Window.Rows.Selection = &signals.Selection{Include: []string{"a"}}
		first, err := l.Query(t.Context(), request)
		require.NoError(t, err)
		require.Equal(t, []string{"a 3"}, bodiesOf(first))

		request.Window.Rows.Cursor = first.NextCursor
		second, err := l.Query(t.Context(), request)
		require.NoError(t, err)
		require.Equal(t, []string{"a 2"}, bodiesOf(second))

		request.Window.Rows.Selection = &signals.Selection{Include: []string{"a", "b"}}
		_, err = l.Query(t.Context(), request)
		require.Error(t, err)
	})
}
