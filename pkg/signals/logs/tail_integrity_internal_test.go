package logs

import (
	"encoding/base64"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// pageAll reads every page of a query, and returns the bodies of the pages in order.
func pageAll(t *testing.T, l *Service, limit int, names ...string) [][]string {
	t.Helper()
	var pages [][]string
	cursor := ""
	for range 50 {
		page, err := l.Query(t.Context(), subjectsQuery(limit, cursor, names...))
		require.NoError(t, err)
		require.NoError(t, page.Validate())
		pages = append(pages, bodiesOf(page))
		if cursor = page.NextCursor; cursor == "" {
			return pages
		}
	}
	t.Fatal("the pages do not end")
	return nil
}

// A row that the bytes of a page leave out is for the next page, and a row that comes later and is older than it is
// not on this page either: the cursor of the page is the oldest row that it holds, and every row older than that is
// for the next.
func TestARowsReadNeverSkipsARowThatTheBytesOfAPageLeftOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		big := strings.Repeat("x", 600<<10)
		stats := &tailStats{}
		l := subjectService(t, newFakeClock(), map[string]map[string]string{"web": {
			// in the order of the stream: the older big row, the newer big row (which takes the older out), and a small row
			// that is older than both and would fit
			"main": ts(5, "five "+big) + ts(10, "ten "+big) + ts(3, "three"),
		}}, stats)
		pages := pageAll(t, l, 100, "web")
		var all []string
		for _, p := range pages {
			for _, b := range p {
				all = append(all, strings.SplitN(b, " ", 2)[0])
			}
		}
		require.Equal(t, []string{"ten", "five", "three"}, all, "every row, once, newest first")
		require.Greater(t, len(pages), 1, "the bytes of a page do not hold them all")
	})
}

// A cursor is for one place in one query: a byte of it that is changed, in the time, the source or the position, and
// not only in what names the query, is refused.
func TestACursorThatWasChangedInAnyByteIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := &tailStats{}
		l := subjectService(t, newFakeClock(), map[string]map[string]string{
			"web": {"main": lines("m", 1, 30), "side": lines("s", 31, 60)},
		}, stats)
		first, err := l.Query(t.Context(), subjectsQuery(10, "", "web"))
		require.NoError(t, err)
		require.NotEmpty(t, first.NextCursor)
		raw, err := base64.RawURLEncoding.DecodeString(first.NextCursor)
		require.NoError(t, err)
		for i := range raw {
			changed := append([]byte(nil), raw...)
			changed[i] ^= 1
			_, err = l.Query(t.Context(), subjectsQuery(10, base64.RawURLEncoding.EncodeToString(changed), "web"))
			var refusal *signals.Error
			require.ErrorAs(t, err, &refusal, "byte %d of the cursor", i)
			require.Equal(t, signals.RuleCursor, refusal.Rule)
		}
		_, err = l.Query(t.Context(), subjectsQuery(10, first.NextCursor, "web"))
		require.NoError(t, err, "the cursor as it was issued")
	})
}

// A cursor is for the whole query: the order, and the signals that were asked, are part of it as the window is.
func TestACursorIsBoundToTheOrderAndTheSignalsOfItsQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stats := &tailStats{}
		l := subjectService(t, newFakeClock(), map[string]map[string]string{"web": {"main": lines("m", 1, 30)}}, stats)
		first, err := l.Query(t.Context(), subjectsQuery(10, "", "web"))
		require.NoError(t, err)
		require.NotEmpty(t, first.NextCursor)

		order := subjectsQuery(10, first.NextCursor, "web")
		order.Window.Rows.Order = signals.OrderOldestFirst
		other := subjectsQuery(10, first.NextCursor, "web")
		other.Signals = []string{"pod.logs", "pod.more"}
		for name, req := range map[string]signals.QueryRequest{"the order": order, "the signals": other} {
			_, err = l.Query(t.Context(), req)
			var refusal *signals.Error
			require.ErrorAs(t, err, &refusal, name)
			require.Equal(t, signals.RuleCursor, refusal.Rule, name)
		}
	})
}

// A source that is listed between two pages does not move the place that a cursor names: the cursor names a source by
// its subject and id, and not by where it was in a list, so no row is repeated and none is skipped.
func TestASourceThatAppearsBetweenPagesDoesNotMoveACursor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		texts := map[string]map[string]string{"web": {}}
		stats := &tailStats{}
		// the two sources have a line at each of the same times: the order inside a time is by source
		both := lines("x", 1, 10)
		texts["web"]["m1"], texts["web"]["m2"] = both, both
		l := subjectService(t, newFakeClock(), texts, stats)

		first, err := l.Query(t.Context(), subjectsQuery(3, "", "web"))
		require.NoError(t, err)
		require.Len(t, bodiesOf(first), 3)
		texts["web"]["a0"] = "" // a source that sorts before the others, and has no lines

		got := len(bodiesOf(first))
		cursor := first.NextCursor
		for cursor != "" {
			page, pageErr := l.Query(t.Context(), subjectsQuery(3, cursor, "web"))
			require.NoError(t, pageErr)
			got += len(bodiesOf(page))
			cursor = page.NextCursor
		}
		require.Equal(t, 20, got, "every line of the two sources, once")
	})
}
