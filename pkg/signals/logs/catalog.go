package logs

import (
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// entry is a source in the catalog of a session.
type entry struct {
	// src is the source as the resolver gave it, copied.
	src LogSource
	// labels are the labels of the source as a frame holds them.
	labels []signals.Label
	// text is what a text filter searches.
	text string
	// ref is the handle of the source in the scheduler, or zero for a source that the scheduler does not hold.
	ref SourceRef
	// removed says that the source left the catalog; removedAt is when, in the order of the session's changes.
	removed   bool
	removedAt uint64
	// selected and pinned are what the selection said of the source when it was last applied.
	selected, pinned bool
}

// newEntry copies a source that is within the bounds (sourceProblem) into an entry.
func newEntry(src LogSource) *entry {
	src.Labels = maps.Clone(src.Labels)
	src.Rank = slices.Clone(src.Rank)
	return &entry{src: src, labels: sortedLabels(src.Labels), text: searchText(&src)}
}

// baseInfo is the source as the catalog describes it, in the state that the catalog gives it: available, or removed.
// A page and a report of a source that the scheduler holds say its state from the scheduler.
func (e *entry) baseInfo() signals.SourceInfo {
	state := signals.StateAvailable
	if e.removed {
		state = signals.StateRemoved
	}
	return signals.SourceInfo{
		ID: e.src.ID, Kind: e.src.Kind, Label: e.src.Label, Labels: e.labels, Default: e.src.Default, State: state,
	}
}

// refuseHost is the refusal of a request of the host that is wrong in a way that it is told, in a sentence of this
// package that holds nothing of what it sent.
func refuseHost(rule signals.Rule, detail string) error {
	return &signals.Error{Rule: rule, Row: signals.NoRow, Detail: detail}
}

func invalidCursor() error {
	return refuseHost(signals.RuleCursor, "the cursor is not one that this session issued")
}

// catalog is the sources of a session by id. It is owned by the session, which holds its lock.
type catalog struct {
	byID   map[string]*entry
	dims   []Dimension
	sorted []*entry
	stale  bool
}

func newCatalog(dims []Dimension) *catalog {
	return &catalog{byID: make(map[string]*entry), dims: dims}
}

// put adds an entry, or replaces the one with its id.
func (c *catalog) put(e *entry) {
	c.byID[e.src.ID] = e
	c.stale = true
}

func (c *catalog) get(id string) *entry { return c.byID[id] }

// drop forgets an entry.
func (c *catalog) drop(id string) {
	delete(c.byID, id)
	c.stale = true
}

// live is the sources that are not removed.
func (c *catalog) live() int {
	n := 0
	for _, e := range c.byID {
		if !e.removed {
			n++
		}
	}
	return n
}

// compareEntries orders entries by label, then id.
func compareEntries(a, b *entry) int {
	return cmp.Or(cmp.Compare(a.src.Label, b.src.Label), cmp.Compare(a.src.ID, b.src.ID))
}

// rows returns the entries in the order of a catalog: label, then id.
func (c *catalog) rows() []*entry {
	if c.stale || len(c.sorted) != len(c.byID) {
		c.sorted = slices.SortedFunc(maps.Values(c.byID), compareEntries)
		c.stale = false
	}
	return c.sorted
}

func pageLimit(n int) int {
	switch {
	case n <= 0:
		return signals.DefaultPageSize
	case n > signals.MaxPageSize:
		return signals.MaxPageSize
	}
	return n
}

// encodeCursor names an entry's place in the order of a catalog: its label and its id.
func encodeCursor(e *entry) string {
	b := binary.AppendUvarint(nil, uint64(len(e.src.Label)))
	b = append(b, e.src.Label...)
	b = binary.AppendUvarint(b, uint64(len(e.src.ID)))
	b = append(b, e.src.ID...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeCursor reads a cursor, which is the host's text: it is bounded, read as two texts that fill it, and refused
// as one whole when it is anything else. The entry that it returns has only a label and an id.
func decodeCursor(cursor string) (entry, error) {
	if len(cursor) > signals.MaxPageCursorBytes {
		return entry{}, invalidCursor()
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return entry{}, invalidCursor()
	}
	text := func(limit int) (string, bool) {
		n, k := binary.Uvarint(raw)
		if k <= 0 || n > uint64(limit) || n > uint64(len(raw)-k) { //nolint:gosec // len(raw) is at least k.
			return "", false
		}
		end := k + int(n) //nolint:gosec // n is at most limit.
		s := string(raw[k:end])
		raw = raw[end:]
		return s, true
	}
	var e entry
	var ok bool
	if e.src.Label, ok = text(signals.MaxSourceLabelBytes); !ok {
		return entry{}, invalidCursor()
	}
	if e.src.ID, ok = text(signals.MaxSourceIDBytes); !ok || len(raw) != 0 {
		return entry{}, invalidCursor()
	}
	return e, nil
}

// filter keeps the entries that a catalog call is about.
type filter struct {
	needle string
	where  []signals.DimensionFilter
	states map[signals.SourceState]struct{} // nil: every state but removed
}

func newFilter(text string, where []signals.DimensionFilter, states []signals.SourceState) filter {
	f := filter{needle: foldNeedle(text), where: where}
	if len(states) > 0 {
		f.states = make(map[signals.SourceState]struct{}, len(states))
		for _, s := range states {
			f.states[s] = struct{}{}
		}
	}
	return f
}

// inScope reports whether the entry passes the filter's text and states: the parts that facets do not leave out.
func (f *filter) inScope(e *entry, info *signals.SourceInfo) bool {
	if f.states == nil {
		if info.State == signals.StateRemoved {
			return false
		}
	} else if _, ok := f.states[info.State]; !ok {
		return false
	}
	return matchText(e.text, f.needle)
}

func (f *filter) keeps(e *entry, info *signals.SourceInfo) bool {
	return f.inScope(e, info) && matchWhere(e.src.Labels, f.where)
}

// list returns a page of the catalog, the sources as infoOf says they are. The counts and the facets come with the
// first page.
func (c *catalog) list(
	req signals.SourcesRequest, infoOf func(*entry) signals.SourceInfo, revision uint64,
) (signals.SourcePage, error) {
	f := newFilter(req.Text, req.Where, req.States)
	limit := pageLimit(req.Limit)
	rows := c.rows()
	start := 0
	if req.Cursor != "" {
		after, err := decodeCursor(req.Cursor)
		if err != nil {
			return signals.SourcePage{}, err
		}
		start = sort.Search(len(rows), func(i int) bool { return compareEntries(rows[i], &after) > 0 })
	}
	page := signals.SourcePage{Revision: revision, Sources: make([]signals.SourceInfo, 0, min(limit, len(rows)-start))}
	var last *entry
	for i := start; i < len(rows); i++ {
		info := infoOf(rows[i])
		if !f.keeps(rows[i], &info) {
			continue
		}
		if len(page.Sources) == limit {
			page.Next = encodeCursor(last)
			break
		}
		page.Sources = append(page.Sources, info)
		last = rows[i]
	}
	if req.Cursor == "" {
		page.Total = new(c.live())
		matching, facets := c.facetsOf(&f, infoOf)
		page.Matching = &matching
		page.Facets = facets
	}
	return page, nil
}

// facetsOf counts the sources that match the filter and, for each declared dimension, the values of the sources that
// match every filter but the dimension's own.
//
//nolint:gocognit // The count of v2, kept as it was: one pass over the sources, one counter for each dimension.
func (c *catalog) facetsOf(f *filter, infoOf func(*entry) signals.SourceInfo) (int, []signals.Facet) {
	matching := 0
	counts := make([]map[string]int, len(c.dims))
	for i := range counts {
		counts[i] = make(map[string]int)
	}
	for _, e := range c.rows() {
		info := infoOf(e)
		if !f.inScope(e, &info) {
			continue
		}
		failing, anyFail, multiple := "", false, false
		for j := range f.where {
			if matchFilter(e.src.Labels, &f.where[j]) {
				continue
			}
			if !anyFail {
				anyFail, failing = true, f.where[j].Key
			} else if f.where[j].Key != failing {
				multiple = true
				break
			}
		}
		if multiple {
			continue
		}
		if !anyFail {
			matching++
		}
		for d := range c.dims {
			if anyFail && c.dims[d].Key != failing {
				continue
			}
			if value, ok := e.src.Labels[c.dims[d].Key]; ok {
				counts[d][value]++
			}
		}
	}
	if len(c.dims) == 0 {
		return matching, nil
	}
	facets := make([]signals.Facet, len(c.dims))
	for d := range c.dims {
		values := facetValuesOf(counts[d])
		slices.SortFunc(values, func(a, b signals.FacetValue) int {
			return cmp.Or(cmp.Compare(*b.Count, *a.Count), cmp.Compare(a.Value, b.Value))
		})
		facets[d] = signals.Facet{Key: c.dims[d].Key, Values: values}
		if len(values) > signals.MaxFacetValues {
			facets[d].Values, facets[d].More = values[:signals.MaxFacetValues], true
		}
	}
	return matching, facets
}

// facetValuesOf lists the values of a dimension with how many sources have each, in no order. The counts are held in
// one allocation.
func facetValuesOf(counts map[string]int) []signals.FacetValue {
	held := make([]int, 0, len(counts))
	values := make([]signals.FacetValue, 0, len(counts))
	for value, n := range counts {
		held = append(held, n)
		values = append(values, signals.FacetValue{Value: value, Count: &held[len(held)-1]})
	}
	return values
}

// valuesOf lists every value of a dimension among the sources that are not removed, in value order.
func (c *catalog) valuesOf(key string) []signals.FacetValue {
	counts := make(map[string]int)
	for _, e := range c.byID {
		if e.removed {
			continue
		}
		if value, ok := e.src.Labels[key]; ok {
			counts[value]++
		}
	}
	values := facetValuesOf(counts)
	slices.SortFunc(values, func(a, b signals.FacetValue) int { return cmp.Compare(a.Value, b.Value) })
	return values
}

// facetValues returns a page of the values of one dimension, which the resource has declared.
func (c *catalog) facetValues(req signals.FacetValuesRequest) (signals.FacetValuePage, error) {
	if !slices.ContainsFunc(c.dims, func(d Dimension) bool { return d.Key == req.Key }) {
		return signals.FacetValuePage{}, refuseHost(signals.RuleRequest, "the resource has no such dimension")
	}
	values := c.valuesOf(req.Key)
	start := 0
	if req.Cursor != "" {
		if len(req.Cursor) > signals.MaxPageCursorBytes {
			return signals.FacetValuePage{}, invalidCursor()
		}
		raw, err := base64.RawURLEncoding.DecodeString(req.Cursor)
		if err != nil || len(raw) > signals.MaxSourceLabelValueBytes {
			return signals.FacetValuePage{}, invalidCursor()
		}
		after := string(raw)
		start = sort.Search(len(values), func(i int) bool { return values[i].Value > after })
	}
	needle := foldNeedle(req.Text)
	limit := pageLimit(req.Limit)
	page := signals.FacetValuePage{}
	for i := start; i < len(values); i++ {
		if !strings.Contains(strings.ToLower(values[i].Value), needle) {
			continue
		}
		if len(page.Values) == limit {
			page.Next = base64.RawURLEncoding.EncodeToString([]byte(page.Values[limit-1].Value))
			break
		}
		page.Values = append(page.Values, values[i])
	}
	return page, nil
}
