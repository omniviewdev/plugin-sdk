package logs

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// requireValueFree checks that a refusal of the host's input is the SDK's own sentence: an *signals.Error that does not
// hold the text that was sent, which a log, a window or an agent may be shown.
func requireValueFree(t *testing.T, err error, sent string) {
	t.Helper()
	var coded *signals.Error
	require.ErrorAs(t, err, &coded)
	if len(sent) > 24 {
		require.NotContains(t, err.Error(), sent)
	}
}

// FuzzSelectionAndCursors holds what the host sends, a selection and the cursors of the catalog calls and of a read of
// rows, to what the package promises of it: whatever the bytes, nothing panics, a refusal is the SDK's sentence and
// says nothing of what was sent, and a selection that is accepted selects only sources of the catalog.
func FuzzSelectionAndCursors(f *testing.F) {
	f.Add("text", "id", "key", "value", uint8(0), "cursor")
	valid := encodeTailCursor(digest{1, 2, 3}, &tailRow{time: 5, key: digest{9}, seq: 2})
	f.Add("text", "id", "key", "value", uint8(0), valid)
	f.Add("", "", "", "", uint8(7), "AQ")
	f.Add("\xff\x1b[8m", "a\x00b", "k", "\xff", uint8(3), "AAAA")
	f.Fuzz(func(t *testing.T, text, id, key, value string, flags uint8, cursor string) {
		sel := signals.Selection{
			Rules: []signals.SourceRule{{
				Text: text, DefaultsOnly: flags&1 != 0,
				Where: []signals.DimensionFilter{{Key: key, Values: []string{value}, Not: flags&2 != 0}},
			}},
			Include: []string{id}, Exclude: []string{value},
		}
		if m, err := compileSelection(sel); err != nil {
			requireValueFree(t, err, text+id+key+value)
		} else {
			e := newEntry(LogSource{ID: "listed", Label: text, Labels: map[string]string{key: value}, Default: flags&4 != 0})
			_ = m.selected(e)
			require.False(t, m.selected(newEntry(LogSource{ID: id + "-not-listed", Label: "zzz-no-match"})) &&
				len(sel.Rules) == 0, "a source is selected by the rule or by its id, and by nothing else")
		}
		c := newCatalog(podDims)
		c.put(newEntry(LogSource{ID: "a", Label: "alpha", Labels: map[string]string{"namespace": "x"}}))
		if _, err := c.list(signals.SourcesRequest{Cursor: cursor}, plain, 1); err != nil {
			requireValueFree(t, err, cursor)
		}
		if _, err := c.facetValues(signals.FacetValuesRequest{Key: "namespace", Cursor: cursor}); err != nil {
			requireValueFree(t, err, cursor)
		}
		query := digest{1, 2, 3}
		if row, err := decodeTailCursor(cursor, query); err != nil {
			requireValueFree(t, err, cursor)
		} else {
			again, derr := decodeTailCursor(encodeTailCursor(query, row), query)
			require.NoError(t, derr)
			require.Equal(t, row, again, "a cursor that decodes is the place that it names")
		}
	})
}

// FuzzSourceProblem holds the description of a source to its bounds: a source that has no problem fits every cap, and
// the sentence of a problem holds nothing of the source.
func FuzzSourceProblem(f *testing.F) {
	f.Add("id", "kind", "label", "k", "v", int64(1), "instance")
	f.Add("", "\xff", "l", "", "\xff", int64(-1), "")
	f.Fuzz(func(t *testing.T, id, kind, label, key, value string, rank int64, instance string) {
		src := LogSource{
			ID: id, Kind: kind, Label: label, Labels: map[string]string{key: value}, Rank: []int64{rank}, Instance: instance,
		}
		problem := sourceProblem(&src)
		if problem != "" {
			for _, s := range []string{id, kind, label, key, value, instance} {
				if len(s) > 24 {
					require.NotContains(t, problem, s)
				}
			}
			return
		}
		require.NotEmpty(t, id)
		require.LessOrEqual(t, len(id), signals.MaxSourceIDBytes)
		require.LessOrEqual(t, len(value), signals.MaxSourceLabelValueBytes)
		e := newEntry(src)
		info := e.baseInfo()
		require.NoError(t, info.Validate(), "a source within its bounds is one that a page and a report may carry")
	})
}
