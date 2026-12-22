package logs

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// podDims is the dimensions of the fixtures, which no test changes.
//
//nolint:gochecknoglobals // A fixture.
var podDims = []Dimension{{Key: "namespace", Label: "Namespace"}, {Key: "container", Label: "Container"}}

func src(id, label string, labels map[string]string) LogSource {
	return LogSource{ID: id, Label: label, Labels: labels, Default: true}
}

func catalogOf(t *testing.T, dims []Dimension, sources ...LogSource) *catalog {
	t.Helper()
	c := newCatalog(dims)
	for _, s := range sources {
		require.Empty(t, sourceProblem(&s))
		c.put(newEntry(s))
	}
	return c
}

func plain(e *entry) signals.SourceInfo { return e.baseInfo() }

func ids(page signals.SourcePage) []string {
	out := make([]string, len(page.Sources))
	for i, s := range page.Sources {
		out[i] = s.ID
	}
	return out
}

func manySources(n int) []LogSource {
	out := make([]LogSource, n)
	for i := range out {
		id := fmt.Sprintf("s%04d", i)
		labels := map[string]string{"namespace": "ns" + strconv.Itoa(i%3), "container": "c" + strconv.Itoa(i%5)}
		out[i] = src(id, "label "+id, labels)
	}
	return out
}

func TestListSourcesPagesByKeysetOnLabelThenID(t *testing.T) {
	c := catalogOf(t, podDims, src("b", "same", nil), src("a", "same", nil), src("z", "alpha", nil), src("c", "zeta", nil))
	page, err := c.list(signals.SourcesRequest{Limit: 3}, plain, 7)
	require.NoError(t, err)
	require.Equal(t, []string{"z", "a", "b"}, ids(page), "by label, then id")
	require.NotEmpty(t, page.Next)
	require.Equal(t, uint64(7), page.Revision)
	rest, err := c.list(signals.SourcesRequest{Limit: 3, Cursor: page.Next}, plain, 7)
	require.NoError(t, err)
	require.Equal(t, []string{"c"}, ids(rest))
	require.Empty(t, rest.Next)
	require.NoError(t, page.Validate())
}

func TestACursorSurvivesChangesBehindAndAheadOfIt(t *testing.T) {
	c := catalogOf(t, podDims, manySources(10)...)
	page, err := c.list(signals.SourcesRequest{Limit: 4}, plain, 1)
	require.NoError(t, err)
	c.put(newEntry(src("s9999", "label s9999", nil)))
	c.put(newEntry(src("aaa", "a first label", nil)))
	rest, err := c.list(signals.SourcesRequest{Limit: 200, Cursor: page.Next}, plain, 2)
	require.NoError(t, err)
	require.Equal(t, "s0004", rest.Sources[0].ID, "what joined behind the position is not seen by the walk")
	require.Contains(t, ids(rest), "s9999", "and what joined ahead is")
}

func TestListSourcesFiltersWithTheSharedMatcher(t *testing.T) {
	c := catalogOf(t, podDims, manySources(30)...)
	page, err := c.list(signals.SourcesRequest{
		Text: "S000", Where: []signals.DimensionFilter{{Key: "namespace", Values: []string{"ns1"}}}, Limit: 200,
	}, plain, 1)
	require.NoError(t, err)
	for _, s := range page.Sources {
		require.Equal(t, "ns1", labelOf(s, "namespace"))
		require.Contains(t, s.ID, "s000")
	}
	require.NotEmpty(t, page.Sources)
	require.Equal(t, len(page.Sources), *page.Matching)
}

func labelOf(s signals.SourceInfo, key string) string {
	for _, l := range s.Labels {
		if l.Key == key {
			return l.Value
		}
	}
	return ""
}

func TestTheSizeOfAPageIsBounded(t *testing.T) {
	c := catalogOf(t, podDims, manySources(300)...)
	page, err := c.list(signals.SourcesRequest{Limit: 100000}, plain, 1)
	require.NoError(t, err)
	require.Len(t, page.Sources, signals.MaxPageSize)
	page, err = c.list(signals.SourcesRequest{}, plain, 1)
	require.NoError(t, err)
	require.Len(t, page.Sources, signals.DefaultPageSize)
}

// A cursor comes from the host, and is read as untrusted text: whatever it holds, the answer is a refusal that does not
// say what it held, or a page.
func TestACursorThatThisCallDidNotIssueIsRefusedWithoutBeingEchoed(t *testing.T) {
	c := catalogOf(t, podDims, manySources(5)...)
	trailing := append(binary.AppendUvarint(append(binary.AppendUvarint(nil, 1), 'a'), 1), 'b', 'x')
	huge := binary.AppendUvarint(nil, 1<<62)
	overflow := binary.AppendUvarint(huge, 5)
	for name, cursor := range map[string]string{
		"not base64":             "!!! secret-token",
		"a length past the data": base64.RawURLEncoding.EncodeToString(overflow),
		"a length of one only":   base64.RawURLEncoding.EncodeToString([]byte{5}),
		"trailing bytes":         base64.RawURLEncoding.EncodeToString(trailing),
	} {
		_, err := c.list(signals.SourcesRequest{Cursor: cursor}, plain, 1)
		var coded *signals.Error
		require.ErrorAs(t, err, &coded, name)
		require.Equal(t, signals.RuleCursor, coded.Rule, name)
		require.NotContains(t, err.Error(), "secret-token", name)
		_, err = c.facetValues(signals.FacetValuesRequest{Key: "namespace", Cursor: cursor})
		if name == "not base64" {
			require.Error(t, err, name)
			require.NotContains(t, err.Error(), "secret-token")
		}
	}
}

func TestCountsAndFacetsComeWithTheFirstPageOnly(t *testing.T) {
	c := catalogOf(t, podDims, manySources(30)...)
	first, err := c.list(signals.SourcesRequest{Limit: 10}, plain, 1)
	require.NoError(t, err)
	require.Equal(t, 30, *first.Total)
	require.Equal(t, 30, *first.Matching)
	require.Len(t, first.Facets, 2)
	next, err := c.list(signals.SourcesRequest{Limit: 10, Cursor: first.Next}, plain, 1)
	require.NoError(t, err)
	require.Nil(t, next.Total)
	require.Nil(t, next.Matching)
	require.Empty(t, next.Facets)
}

func TestFacetCountsLeaveOutTheFiltersOfTheirOwnDimension(t *testing.T) {
	c := catalogOf(t, podDims,
		src("1", "a", map[string]string{"namespace": "x", "container": "app"}),
		src("2", "b", map[string]string{"namespace": "y", "container": "app"}),
		src("3", "c", map[string]string{"namespace": "y", "container": "sidecar"}))
	where := []signals.DimensionFilter{{Key: "namespace", Values: []string{"y"}}}
	page, err := c.list(signals.SourcesRequest{Where: where}, plain, 1)
	require.NoError(t, err)
	require.Equal(t, 2, *page.Matching)
	byKey := map[string]map[string]int{}
	for _, f := range page.Facets {
		byKey[f.Key] = map[string]int{}
		for _, v := range f.Values {
			byKey[f.Key][v.Value] = *v.Count
		}
	}
	require.Equal(t, map[string]int{"x": 1, "y": 2}, byKey["namespace"], "the namespace facet ignores its own filter")
	require.Equal(t, map[string]int{"app": 1, "sidecar": 1}, byKey["container"], "the other facets follow it")
}

func TestAFacetListsAtMostTwentyValuesAndSaysThereAreMore(t *testing.T) {
	sources := make([]LogSource, 30)
	for i := range sources {
		sources[i] = src(fmt.Sprintf("s%02d", i), "l", map[string]string{"namespace": fmt.Sprintf("ns%02d", i)})
	}
	page, err := catalogOf(t, podDims, sources...).list(signals.SourcesRequest{}, plain, 1)
	require.NoError(t, err)
	facet := page.Facets[0]
	require.Len(t, facet.Values, signals.MaxFacetValues)
	require.True(t, facet.More)
	require.NoError(t, page.Validate())
}

func TestListFacetValuesPagesTheValuesOfOneDimension(t *testing.T) {
	c := catalogOf(t, podDims, manySources(50)...)
	first, err := c.facetValues(signals.FacetValuesRequest{Key: "container", Limit: 2})
	require.NoError(t, err)
	require.Len(t, first.Values, 2)
	require.Equal(t, "c0", first.Values[0].Value, "in value order")
	require.NotEmpty(t, first.Next)
	rest, err := c.facetValues(signals.FacetValuesRequest{Key: "container", Limit: 10, Cursor: first.Next})
	require.NoError(t, err)
	require.Len(t, rest.Values, 3)
	require.Empty(t, rest.Next)
	filtered, err := c.facetValues(signals.FacetValuesRequest{Key: "container", Text: "C3"})
	require.NoError(t, err)
	require.Len(t, filtered.Values, 1, "the text is matched in any case")
	_, err = c.facetValues(signals.FacetValuesRequest{Key: "no such dimension"})
	var coded *signals.Error
	require.ErrorAs(t, err, &coded)
	require.Equal(t, signals.RuleRequest, coded.Rule, "a dimension that the resource did not declare")
}

func TestARemovedSourceIsListedOnlyWhenItsStateIsAsked(t *testing.T) {
	c := catalogOf(t, podDims, manySources(3)...)
	gone := c.get("s0001")
	gone.removed = true
	page, err := c.list(signals.SourcesRequest{}, plain, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"s0000", "s0002"}, ids(page))
	require.Equal(t, 2, c.live())
	require.Equal(t, 2, *page.Total)
	page, err = c.list(signals.SourcesRequest{States: []signals.SourceState{signals.StateRemoved}}, plain, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"s0001"}, ids(page))
}

func TestThePageOfAHugeCatalogIsBoundedAndTheWalkVisitsEverySourceOnce(t *testing.T) {
	c := catalogOf(t, podDims, manySources(2500)...)
	seen := map[string]bool{}
	cursor := ""
	pages := 0
	for {
		page, err := c.list(signals.SourcesRequest{Limit: 200, Cursor: cursor}, plain, 1)
		require.NoError(t, err)
		require.LessOrEqual(t, len(page.Sources), signals.MaxPageSize)
		require.LessOrEqual(t, len(page.Next), signals.MaxPageCursorBytes)
		for _, s := range page.Sources {
			require.False(t, seen[s.ID])
			seen[s.ID] = true
		}
		pages++
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	require.Len(t, seen, 2500)
	require.Equal(t, 13, pages)
	_ = strings.Repeat
}
