package logsv2

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func mkRow(id, label string, labels map[string]string, mods ...func(*row)) row {
	src := LogSource{ID: id, Label: label, Labels: labels, Default: true}
	r := row{
		info: SourceInfo{Ref: SourceRef{ID: id}, Label: label, Labels: labels, Default: true, State: StateAvailable},
		text: searchText(&src),
	}
	for _, m := range mods {
		m(&r)
	}
	return r
}

func inState(s SourceState) func(*row) { return func(r *row) { r.info.State = s } }

func selectedRow(r *row) { r.info.Selected = true }

func withRank(rank ...int64) func(*row) { return func(r *row) { r.rank = rank } }

func viewOf(dims []string, rows ...row) *catalogView {
	declared := make([]SourceDimension, len(dims))
	for i, k := range dims {
		declared[i] = SourceDimension{Key: k, Label: k}
	}
	return newCatalogView(rows, 7, declared)
}

func pageIDs(p *SourcePage) []string {
	out := make([]string, len(p.Sources))
	for i, s := range p.Sources {
		out[i] = s.Label + "/" + s.Ref.ID
	}
	return out
}

func mustList(t *testing.T, v *catalogView, req ListSourcesRequest) *SourcePage {
	t.Helper()
	page, err := v.list(req)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func TestListSourcesPagesByKeysetOnLabelThenID(t *testing.T) {
	rows := []row{
		mkRow("2", "b", nil), mkRow("9", "a", nil), mkRow("1", "a", nil), mkRow("3", "c", nil), mkRow("1", "b", nil),
	}
	v := viewOf(nil, rows...)
	p1 := mustList(t, v, ListSourcesRequest{Limit: 2})
	if got, want := pageIDs(p1), []string{"a/1", "a/9"}; !slices.Equal(got, want) {
		t.Fatalf("first page %v, want %v", got, want)
	}
	if p1.Next == "" || p1.Revision != 7 {
		t.Fatalf("first page next %q revision %d", p1.Next, p1.Revision)
	}
	p2 := mustList(t, v, ListSourcesRequest{Limit: 2, Cursor: p1.Next})
	if got, want := pageIDs(p2), []string{"b/1", "b/2"}; !slices.Equal(got, want) {
		t.Fatalf("second page %v, want %v", got, want)
	}
	p3 := mustList(t, v, ListSourcesRequest{Limit: 2, Cursor: p2.Next})
	if got, want := pageIDs(p3), []string{"c/3"}; !slices.Equal(got, want) || p3.Next != "" {
		t.Fatalf("last page %v next %q, want %v and none", got, p3.Next, want)
	}
}

func TestListSourcesCursorSurvivesChangesBehindAndAheadOfIt(t *testing.T) {
	before := viewOf(nil, mkRow("1", "a", nil), mkRow("9", "a", nil), mkRow("1", "b", nil), mkRow("3", "c", nil))
	p1 := mustList(t, before, ListSourcesRequest{Limit: 2})
	// "a/9" leaves, "a/5" joins behind the cursor and "b/2" joins ahead of it.
	after := viewOf(nil, mkRow("1", "a", nil), mkRow("5", "a", nil), mkRow("1", "b", nil), mkRow("2", "b", nil), mkRow("3", "c", nil))
	p2 := mustList(t, after, ListSourcesRequest{Limit: 10, Cursor: p1.Next})
	if got, want := pageIDs(p2), []string{"b/1", "b/2", "c/3"}; !slices.Equal(got, want) {
		t.Fatalf("page after the change %v, want %v", got, want)
	}
}

func TestListSourcesFiltersWithTheSharedMatcher(t *testing.T) {
	v := viewOf([]string{"pod", "container"},
		mkRow("web-1/nginx", "web-1 · nginx", map[string]string{"pod": "web-1", "container": "nginx"}, selectedRow),
		mkRow("web-1/sidecar", "web-1 · sidecar", map[string]string{"pod": "web-1", "container": "sidecar"}, inState(StateStreaming)),
		mkRow("web-2/nginx", "web-2 · nginx", map[string]string{"pod": "web-2", "container": "nginx"}, inState(StateFailed)),
		mkRow("old/nginx", "old · nginx", map[string]string{"pod": "old", "container": "nginx"}, inState(StateRemoved)),
	)
	ids := func(req ListSourcesRequest) []string {
		req.Limit = MaxPageSize
		return pageIDs(mustList(t, v, req))
	}
	cases := []struct {
		name string
		req  ListSourcesRequest
		want []string
	}{
		{"everything but removed", ListSourcesRequest{}, []string{"web-1 · nginx/web-1/nginx", "web-1 · sidecar/web-1/sidecar", "web-2 · nginx/web-2/nginx"}},
		{"text", ListSourcesRequest{Text: "SIDECAR"}, []string{"web-1 · sidecar/web-1/sidecar"}},
		{"where", ListSourcesRequest{Where: []DimensionFilter{{Key: "container", Values: []string{"nginx"}}}}, []string{"web-1 · nginx/web-1/nginx", "web-2 · nginx/web-2/nginx"}},
		{"where not", ListSourcesRequest{Where: []DimensionFilter{{Key: "pod", Values: []string{"web-1"}, Not: true}}}, []string{"web-2 · nginx/web-2/nginx"}},
		{"text and where", ListSourcesRequest{Text: "web-1", Where: []DimensionFilter{{Key: "container", Values: []string{"nginx"}}}}, []string{"web-1 · nginx/web-1/nginx"}},
		{"states", ListSourcesRequest{States: []SourceState{StateStreaming, StateFailed}}, []string{"web-1 · sidecar/web-1/sidecar", "web-2 · nginx/web-2/nginx"}},
		{"removed on request", ListSourcesRequest{States: []SourceState{StateRemoved}}, []string{"old · nginx/old/nginx"}},
	}
	for _, c := range cases {
		if got := ids(c.req); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestListSourcesAndARuleKeepTheSameSources(t *testing.T) {
	var rows []row
	var srcs []LogSource
	for i := range 12 {
		labels := map[string]string{"pod": fmt.Sprintf("pod-%d", i%3), "node": fmt.Sprintf("n%d", i%2)}
		if i%4 == 0 {
			delete(labels, "node")
		}
		src := LogSource{ID: fmt.Sprintf("s%02d", i), Label: fmt.Sprintf("Label %02d", i), Labels: labels, Default: true}
		srcs = append(srcs, src)
		rows = append(rows, mkRow(src.ID, src.Label, labels))
	}
	v := viewOf([]string{"pod", "node"}, rows...)
	for _, c := range []struct {
		text  string
		where []DimensionFilter
	}{
		{"", nil},
		{"LABEL 1", nil},
		{"pod-1", []DimensionFilter{{Key: "node", Values: []string{"n1"}}}},
		{"", []DimensionFilter{{Key: "node", Values: []string{"n0"}, Not: true}}},
		{"", []DimensionFilter{{Key: "pod", Values: []string{"pod-0", "pod-2"}}, {Key: "node", Values: []string{"n1"}}}},
		{"nothing", nil},
	} {
		m, err := compileSelection(SourceSelection{Rules: []SourceRule{{Text: c.text, Where: c.where}}})
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for i := range srcs {
			if m.selected(SourceRef{ID: srcs[i].ID}, &srcs[i], searchText(&srcs[i])) {
				want = append(want, srcs[i].Label+"/"+srcs[i].ID)
			}
		}
		got := pageIDs(mustList(t, v, ListSourcesRequest{Text: c.text, Where: c.where, Limit: MaxPageSize}))
		if !slices.Equal(got, want) {
			t.Errorf("text %q where %v: list %v, rule %v", c.text, c.where, got, want)
		}
	}
}

func TestListSourcesPageSizeIsBounded(t *testing.T) {
	rows := make([]row, MaxPageSize+5)
	for i := range rows {
		rows[i] = mkRow(fmt.Sprintf("%04d", i), "l", nil)
	}
	v := viewOf(nil, rows...)
	if got := len(mustList(t, v, ListSourcesRequest{Limit: 10 * MaxPageSize}).Sources); got != MaxPageSize {
		t.Errorf("an oversized page held %d sources, want %d", got, MaxPageSize)
	}
	if got := len(mustList(t, v, ListSourcesRequest{}).Sources); got != DefaultPageSize {
		t.Errorf("a page with no size held %d sources, want %d", got, DefaultPageSize)
	}
}

func TestListSourcesRefusesACursorItDidNotIssue(t *testing.T) {
	v := viewOf(nil, mkRow("1", "a", nil))
	_, err := v.list(ListSourcesRequest{Cursor: "!!not a cursor!!"})
	if code := resourcev2.ErrorCode(err); code != "INVALID_REQUEST" {
		t.Fatalf("got %q (%v), want INVALID_REQUEST", code, err)
	}
}

func TestCountsAndFacetsComeWithTheFirstPageOnly(t *testing.T) {
	v := viewOf([]string{"pod"},
		mkRow("1", "a", map[string]string{"pod": "p1"}),
		mkRow("2", "b", map[string]string{"pod": "p2"}),
		mkRow("3", "c", map[string]string{"pod": "p2"}),
		mkRow("4", "d", map[string]string{"pod": "p2"}, inState(StateRemoved)),
	)
	first := mustList(t, v, ListSourcesRequest{Limit: 1, Where: []DimensionFilter{{Key: "pod", Values: []string{"p2"}}}})
	if first.Total == nil || *first.Total != 3 || first.Matching == nil || *first.Matching != 2 {
		t.Fatalf("first page counts: total %v matching %v, want 3 and 2", first.Total, first.Matching)
	}
	if len(first.Facets) != 1 {
		t.Fatalf("first page facets %v", first.Facets)
	}
	next := mustList(t, v, ListSourcesRequest{Limit: 1, Cursor: first.Next, Where: []DimensionFilter{{Key: "pod", Values: []string{"p2"}}}})
	if next.Total != nil || next.Matching != nil || next.Facets != nil {
		t.Fatalf("a later page carries counts %v %v or facets %v", next.Total, next.Matching, next.Facets)
	}
}

func TestFacetCountsLeaveOutTheFiltersOfTheirOwnDimension(t *testing.T) {
	v := viewOf([]string{"pod", "container"},
		mkRow("1", "1", map[string]string{"pod": "p1", "container": "nginx"}),
		mkRow("2", "2", map[string]string{"pod": "p1", "container": "sidecar"}),
		mkRow("3", "3", map[string]string{"pod": "p2", "container": "nginx"}),
		mkRow("4", "4", map[string]string{"pod": "p2", "container": "nginx"}),
		mkRow("5", "5", map[string]string{"pod": "p3"}),
	)
	page := mustList(t, v, ListSourcesRequest{Where: []DimensionFilter{{Key: "container", Values: []string{"nginx"}}}})
	if len(page.Facets) != 2 || page.Facets[0].Key != "pod" || page.Facets[1].Key != "container" {
		t.Fatalf("facets %v, want pod then container", page.Facets)
	}
	// pod: counted among the sources that satisfy the container filter.
	if got, want := page.Facets[0].Values, []FacetValue{facetValue("p2", 2), facetValue("p1", 1)}; !reflect.DeepEqual(got, want) {
		t.Errorf("pod facet %s, want %s", describeFacetValues(got), describeFacetValues(want))
	}
	// container: counted among every source, its own filter left out.
	if got, want := page.Facets[1].Values, []FacetValue{facetValue("nginx", 3), facetValue("sidecar", 1)}; !reflect.DeepEqual(got, want) {
		t.Errorf("container facet %s, want %s", describeFacetValues(got), describeFacetValues(want))
	}
	if page.Facets[0].More || page.Facets[1].More {
		t.Error("a facet that lists every value says there are more")
	}
}

func TestAFacetListsAtMostTwentyValuesAndSaysThereAreMore(t *testing.T) {
	var rows []row
	for i := range MaxFacetValues + 1 {
		// value v00 has 1 source, v01 has 2, ... so the most frequent come first.
		for j := 0; j <= i; j++ {
			rows = append(rows, mkRow(fmt.Sprintf("%02d-%02d", i, j), "l", map[string]string{"k": fmt.Sprintf("v%02d", i)}))
		}
	}
	page := mustList(t, viewOf([]string{"k"}, rows...), ListSourcesRequest{})
	if len(page.Facets) != 1 {
		t.Fatalf("facets %v, want one", page.Facets)
	}
	facet := page.Facets[0]
	if len(facet.Values) != MaxFacetValues || !facet.More {
		t.Fatalf("facet lists %d values, more %v", len(facet.Values), facet.More)
	}
	if !reflect.DeepEqual(facet.Values[0], facetValue("v20", 21)) || !reflect.DeepEqual(facet.Values[MaxFacetValues-1], facetValue("v01", 2)) {
		t.Fatalf("facet order: first %v last %v", describeFacetValues(facet.Values[:1]), describeFacetValues(facet.Values[MaxFacetValues-1:]))
	}
}

func TestListFacetValuesPagesTheValuesOfOneDimension(t *testing.T) {
	v := viewOf([]string{"pod"},
		mkRow("1", "1", map[string]string{"pod": "web-2"}),
		mkRow("2", "2", map[string]string{"pod": "web-1"}),
		mkRow("3", "3", map[string]string{"pod": "web-2"}),
		mkRow("4", "4", map[string]string{"pod": "db-1"}),
		mkRow("5", "5", map[string]string{"pod": "web-3"}, inState(StateRemoved)),
		mkRow("6", "6", map[string]string{}),
	)
	all, err := v.facetValues(FacetValuesRequest{Key: "pod", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if want := []FacetValue{facetValue("db-1", 1), facetValue("web-1", 1)}; !reflect.DeepEqual(all.Values, want) || all.Next == "" {
		t.Fatalf("first page %s next %q, want %s and a next", describeFacetValues(all.Values), all.Next, describeFacetValues(want))
	}
	rest, err := v.facetValues(FacetValuesRequest{Key: "pod", Limit: 2, Cursor: all.Next})
	if err != nil {
		t.Fatal(err)
	}
	if want := []FacetValue{facetValue("web-2", 2)}; !reflect.DeepEqual(rest.Values, want) || rest.Next != "" {
		t.Fatalf("second page %s next %q, want %s and none", describeFacetValues(rest.Values), rest.Next, describeFacetValues(want))
	}
	matching, err := v.facetValues(FacetValuesRequest{Key: "pod", Text: "WEB"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []FacetValue{facetValue("web-1", 1), facetValue("web-2", 2)}; !reflect.DeepEqual(matching.Values, want) {
		t.Fatalf("values that hold the text %s, want %s", describeFacetValues(matching.Values), describeFacetValues(want))
	}
}

func TestListFacetValuesRefusesADimensionTheResourceDoesNotDeclare(t *testing.T) {
	v := viewOf([]string{"pod"}, mkRow("1", "1", map[string]string{"pod": "p", "node": "n"}))
	_, err := v.facetValues(FacetValuesRequest{Key: "node"})
	if code := resourcev2.ErrorCode(err); code != "INVALID_REQUEST" {
		t.Fatalf("got %q (%v), want INVALID_REQUEST", code, err)
	}
}

func TestSnapshotListsTheWholeCatalogWhileItHoldsFiftySourcesAndSelectedOnesBeyond(t *testing.T) {
	build := func(n int) []row {
		rows := make([]row, n)
		for i := range rows {
			rows[i] = mkRow(fmt.Sprintf("s%03d", i), "l", nil, withRank(int64(i)))
		}
		return rows
	}
	whole := viewOf(nil, build(SnapshotWholeMax)...)
	if got := len(whole.snapshot(2)); got != SnapshotWholeMax {
		t.Fatalf("a catalog of %d sources lists %d", SnapshotWholeMax, got)
	}
	// A removed source is not part of the catalog the snapshot lists.
	withRemoved := viewOf(nil, append(build(SnapshotWholeMax), mkRow("gone", "l", nil, inState(StateRemoved)))...)
	if got := len(withRemoved.snapshot(2)); got != SnapshotWholeMax {
		t.Fatalf("a removed source is listed: %d", got)
	}

	rows := build(SnapshotWholeMax + 1)
	rows[7] = mkRow("s007", "l", nil, selectedRow, withRank(7))
	rows[40] = mkRow("s040", "l", nil, selectedRow, inState(StateStreaming), withRank(40))
	over := viewOf(nil, rows...)
	got := over.snapshot(2)
	if len(got) != 2 || got[0].Ref.ID != "s040" || got[1].Ref.ID != "s007" {
		t.Fatalf("an oversized catalog lists %v, want the streaming source then the other selected one", got)
	}
}

func TestSnapshotOfAnOversizedCatalogListsAtMostTheLimitPlusOneHundredSelectedSources(t *testing.T) {
	rows := make([]row, SnapshotWholeMax+SnapshotSelectedExtra+20)
	for i := range rows {
		rows[i] = mkRow(fmt.Sprintf("s%03d", i), "l", nil, selectedRow, withRank(int64(100-i)))
	}
	rows[3].info.State = StateStreaming
	got := viewOf(nil, rows...).snapshot(2)
	if len(got) != 2+SnapshotSelectedExtra {
		t.Fatalf("snapshot holds %d sources, want %d", len(got), 2+SnapshotSelectedExtra)
	}
	if got[0].Ref.ID != "s003" {
		t.Fatalf("the source that holds a slot is not first: %v", got[0].Ref)
	}
}
