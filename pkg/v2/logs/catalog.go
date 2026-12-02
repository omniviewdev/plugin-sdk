package logsv2

import (
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"slices"
	"sort"
	"strings"
	"sync"
)

const (
	// DefaultPageSize is the page of a catalog call that does not ask for one.
	DefaultPageSize = 50
	// MaxPageSize is the largest page of a catalog call.
	MaxPageSize = 200
	// MaxFacetValues is the most values a facet lists.
	MaxFacetValues = 20
	// SnapshotWholeMax is the most sources a catalog may hold for a snapshot to list it whole. The
	// rule applies only when the total is known: a plugin that does not know it lists the selected sources.
	SnapshotWholeMax = 50
	// SnapshotSelectedExtra is how many sources a snapshot lists beyond the limit when the
	// catalog is too large to list whole: only the selected ones.
	SnapshotSelectedExtra = 100
)

// SourceState is the state of one source, owned by the session scheduler. Its values are the numbers
// of the proto enum and start at 1: the zero value is no state. A state that a newer plugin sends
// and this SDK does not know is kept as it came, so it equals none of the constants below.
type SourceState int

const (
	// StateAvailable is a source in the catalog that is not selected.
	StateAvailable SourceState = iota + 1
	// StateWaiting is a selected source without a slot; see WaitingReason.
	StateWaiting
	// StatePending is a selected source that cannot be opened yet.
	StatePending
	// StateConnecting is a source that holds a slot and is being opened.
	StateConnecting
	// StateStreaming is a source whose stream is open.
	StateStreaming
	// StateReconnecting is a source that holds a slot and whose stream opens again after a
	// transient failure: after a backoff, or at once when the plugin reports a new instance of it.
	StateReconnecting
	// StateEnded is a source whose stream finished on its own.
	StateEnded
	// StateFailed is a source that failed for good.
	StateFailed
	// StateRemoved is a source that left the catalog.
	StateRemoved
)

// holdsSlot reports whether a source in the state counts against the limit.
func (s SourceState) holdsSlot() bool {
	return s == StateConnecting || s == StateStreaming || s == StateReconnecting
}

// WaitingReason says why a selected source has no slot. A reason that a newer plugin sends and this
// SDK does not know is kept as it came: it equals none of the constants below, not even WaitingNone,
// so a host shows the source as waiting for a reason it cannot name.
type WaitingReason int

const (
	// WaitingNone is the reason of a source that is not waiting.
	WaitingNone WaitingReason = iota
	// WaitingLimit means every slot of the session's limit is taken.
	WaitingLimit
	// WaitingBreaker means repeated failures hold promotions back.
	WaitingBreaker
)

// SourceInfo is a source as a session reports it.
type SourceInfo struct {
	Ref            SourceRef
	Kind           string
	Label          string
	Labels         map[string]string
	Default        bool
	State          SourceState
	WaitingReason  WaitingReason
	FailureCode    string
	FailureMessage string
	// EndedMessage says why an ended source has no stream, when its kind said so with an
	// EndedError. It is empty in every other state and for a stream that finished on its own.
	EndedMessage string
	// Selected is true when the session's selection covers the source.
	Selected bool
	// Pinned is true when the selection includes the source.
	Pinned bool
}

// Summary counts the sources of a session. Total, Selected, Waiting, Pending and Failed are nil
// when the plugin does not know the count, as one whose catalog is paged by its provider may not:
// a count that is absent is unknown, never zero. The manager of this SDK knows them all, and a
// host must not assume that every plugin does.
type Summary struct {
	Total    *int
	Selected *int
	// Streaming counts the sources that hold a slot: connecting, streaming or reconnecting.
	Streaming int
	Waiting   *int
	Pending   *int
	Failed    *int
	// FailureClass is the class of the failure that holds promotions back, or of the latest
	// failed source.
	FailureClass string
	Limit        int32
	Ceiling      int32
	// Revision counts the changes of the selection, the limit and the catalog; it starts at 1, and
	// 0 is never sent. A change of the state of a source does not count.
	Revision uint64
	// CatalogStopped is true once the resolver of a session that follows has closed its events: the
	// SDK no longer sees the sources that come or go, so the list is not live. The sources that
	// stream keep streaming. It stays true for the rest of the session. False is a catalog that is
	// followed, and is what a plugin that does not say it means.
	CatalogStopped bool
}

// ListSourcesRequest asks for a page of the catalog.
type ListSourcesRequest struct {
	// Text is the same matcher as SourceRule.Text.
	Text  string
	Where []DimensionFilter
	// States keeps the sources in one of these states; empty: every state but removed. A removed
	// source is listed only when StateRemoved is asked for.
	States []SourceState
	// Cursor is the Next of the previous page of a call with the same text, filters and states;
	// empty for the first page. See SourcePage.Next.
	Cursor string
	// Limit is the page size: at most MaxPageSize; zero: DefaultPageSize.
	Limit int
}

// SourcePage is a page of the catalog in label order, then id.
type SourcePage struct {
	Sources []SourceInfo
	// Next is empty on the last page, and otherwise a cursor. A cursor is opaque text that names a
	// position in the order of the catalog, the label and the id of the last source of the page, and
	// not a snapshot: it does not expire when the catalog changes, and a source that joins before the
	// position is not seen by the walk that holds it. It is good for the session that issued it for as
	// long as the session lasts. It holds the label and the id, so it is as long as they are: at most
	// about 4.2 KB. A host keeps it whole.
	Next string
	// Revision is the revision of the catalog the page was made from; see Summary.Revision.
	Revision uint64
	// Total and Matching, and Facets, are optional and come with the first page.
	Total    *int
	Matching *int
	Facets   []Facet
}

// Facet lists the values of one dimension among the sources that match every filter but
// the dimension's own.
type Facet struct {
	Key string
	// Values are at most MaxFacetValues, the most frequent first.
	Values []FacetValue
	// More is true when the dimension has more values than listed.
	More bool
}

// FacetValue is one value of a dimension and how many sources have it. Count is nil when the plugin
// does not know it.
type FacetValue struct {
	Value string
	Count *int
}

// FacetValuesRequest asks for a page of the values of one dimension.
type FacetValuesRequest struct {
	Key string
	// Text keeps the values that hold it, case-insensitively.
	Text string
	// Cursor is the Next of the previous page of a call with the same key and text; empty for the
	// first page. See FacetValuePage.Next.
	Cursor string
	// Limit is the page size: at most MaxPageSize; zero: DefaultPageSize.
	Limit int
}

// FacetValuePage is a page of the values of a dimension in value order.
type FacetValuePage struct {
	Values []FacetValue
	// Next is empty on the last page, and otherwise a cursor: opaque text that names the last value
	// of the page in the order of the values. It is good for the session that issued it for as long
	// as the session lasts, and it is as long as the value, at most about 700 bytes. A host keeps it
	// whole.
	Next string
}

// row is one source in a catalogView.
type row struct {
	info SourceInfo
	text string
	rank []int64
}

// catalogView is an immutable picture of a session's catalog that the catalog calls read
// without the scheduler.
type catalogView struct {
	rows     []*row // label, id, origin
	live     int    // rows that are not removed
	revision uint64
	dims     []SourceDimension

	facetMu sync.Mutex
	facets  map[string][]FacetValue
}

// compareRows orders rows by label, then id, then origin.
func compareRows(a, b *row) int {
	return cmp.Or(
		cmp.Compare(a.info.Label, b.info.Label),
		cmp.Compare(a.info.Ref.ID, b.info.Ref.ID),
		cmp.Compare(a.info.Ref.Origin, b.info.Ref.Origin),
	)
}

// newCatalogView sorts rows into a view. The view keeps rows; the caller must not touch it
// afterwards.
func newCatalogView(rows []row, revision uint64, dims []SourceDimension) *catalogView {
	sorted := make([]*row, len(rows))
	live := 0
	for i := range rows {
		sorted[i] = &rows[i]
		if rows[i].info.State != StateRemoved {
			live++
		}
	}
	slices.SortFunc(sorted, compareRows)
	return &catalogView{rows: sorted, live: live, revision: revision, dims: dims}
}

func pageLimit(n int) int {
	switch {
	case n <= 0:
		return DefaultPageSize
	case n > MaxPageSize:
		return MaxPageSize
	}
	return n
}

// encodeRowCursor names a row's place in the order of a view.
func encodeRowCursor(r *row) string {
	b := binary.AppendUvarint(nil, uint64(len(r.info.Label)))
	b = append(b, r.info.Label...)
	b = binary.AppendUvarint(b, uint64(len(r.info.Ref.ID)))
	b = append(b, r.info.Ref.ID...)
	b = binary.AppendUvarint(b, uint64(r.info.Ref.Origin))
	return base64.RawURLEncoding.EncodeToString(b)
}

func invalidCursor() error {
	return resourceError("INVALID_REQUEST", "The cursor is not one this call issued.")
}

// decodeRowCursor returns the row a cursor names; only its label, id and origin are set.
func decodeRowCursor(cursor string) (row, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return row{}, invalidCursor()
	}
	var r row
	text := func() (string, bool) {
		n, k := binary.Uvarint(raw)
		if k <= 0 || n > uint64(len(raw)-k) {
			return "", false
		}
		s := string(raw[k : k+int(n)])
		raw = raw[k+int(n):]
		return s, true
	}
	var ok bool
	if r.info.Label, ok = text(); !ok {
		return row{}, invalidCursor()
	}
	if r.info.Ref.ID, ok = text(); !ok {
		return row{}, invalidCursor()
	}
	origin, k := binary.Uvarint(raw)
	if k <= 0 || k != len(raw) || origin > uint64(^uint32(0)) {
		return row{}, invalidCursor()
	}
	r.info.Ref.Origin = uint32(origin)
	return r, nil
}

// filter keeps the rows a catalog call is about.
type filter struct {
	needle string
	where  []DimensionFilter
	states map[SourceState]struct{} // nil: every state but removed
}

func newFilter(text string, where []DimensionFilter, states []SourceState) filter {
	f := filter{needle: foldNeedle(text), where: where}
	if len(states) > 0 {
		f.states = make(map[SourceState]struct{}, len(states))
		for _, s := range states {
			f.states[s] = struct{}{}
		}
	}
	return f
}

// inScope reports whether the row passes the filter's text and states: the parts that
// facets do not leave out.
func (f *filter) inScope(r *row) bool {
	if f.states == nil {
		if r.info.State == StateRemoved {
			return false
		}
	} else if _, ok := f.states[r.info.State]; !ok {
		return false
	}
	return matchText(r.text, f.needle)
}

func (f *filter) keeps(r *row) bool {
	return f.inScope(r) && matchWhere(r.info.Labels, f.where)
}

// list returns a page of the catalog.
func (v *catalogView) list(req ListSourcesRequest) (*SourcePage, error) {
	f := newFilter(req.Text, req.Where, req.States)
	limit := pageLimit(req.Limit)
	start := 0
	if req.Cursor != "" {
		after, err := decodeRowCursor(req.Cursor)
		if err != nil {
			return nil, err
		}
		start = sort.Search(len(v.rows), func(i int) bool { return compareRows(v.rows[i], &after) > 0 })
	}
	page := &SourcePage{Revision: v.revision, Sources: make([]SourceInfo, 0, min(limit, len(v.rows)-start))}
	var last *row
	for i := start; i < len(v.rows); i++ {
		r := v.rows[i]
		if !f.keeps(r) {
			continue
		}
		if len(page.Sources) == limit {
			page.Next = encodeRowCursor(last)
			break
		}
		page.Sources = append(page.Sources, r.info)
		last = r
	}
	if req.Cursor == "" {
		total := v.live
		page.Total = &total
		matching, facets := v.facetsOf(&f)
		page.Matching = &matching
		page.Facets = facets
	}
	return page, nil
}

// facetsOf counts the sources that match the filter and, for each declared dimension, the
// values of the sources that match every filter but the dimension's own.
func (v *catalogView) facetsOf(f *filter) (matching int, facets []Facet) {
	counts := make([]map[string]int, len(v.dims))
	for i := range counts {
		counts[i] = make(map[string]int)
	}
	for i := range v.rows {
		r := v.rows[i]
		if !f.inScope(r) {
			continue
		}
		failing, anyFail := "", false
		multiple := false
		for j := range f.where {
			if matchFilter(r.info.Labels, &f.where[j]) {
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
		for d := range v.dims {
			if anyFail && v.dims[d].Key != failing {
				continue
			}
			if value, ok := r.info.Labels[v.dims[d].Key]; ok {
				counts[d][value]++
			}
		}
	}
	if len(v.dims) == 0 {
		return matching, nil
	}
	facets = make([]Facet, len(v.dims))
	for d := range v.dims {
		values := facetValuesOf(counts[d])
		slices.SortFunc(values, func(a, b FacetValue) int {
			return cmp.Or(cmp.Compare(*b.Count, *a.Count), cmp.Compare(a.Value, b.Value))
		})
		facets[d] = Facet{Key: v.dims[d].Key, Values: values}
		if len(values) > MaxFacetValues {
			facets[d].Values, facets[d].More = values[:MaxFacetValues], true
		}
	}
	return matching, facets
}

// facetValuesOf lists the values of a dimension with how many sources have each, in no order. The
// counts are held in one allocation.
func facetValuesOf(counts map[string]int) []FacetValue {
	held := make([]int, 0, len(counts))
	values := make([]FacetValue, 0, len(counts))
	for value, n := range counts {
		held = append(held, n)
		values = append(values, FacetValue{Value: value, Count: &held[len(held)-1]})
	}
	return values
}

// valuesOf lists every value of a dimension among the sources that are not removed, in
// value order. The list is made once for each view.
func (v *catalogView) valuesOf(key string) []FacetValue {
	v.facetMu.Lock()
	defer v.facetMu.Unlock()
	if values, ok := v.facets[key]; ok {
		return values
	}
	counts := make(map[string]int)
	for i := range v.rows {
		if v.rows[i].info.State == StateRemoved {
			continue
		}
		if value, ok := v.rows[i].info.Labels[key]; ok {
			counts[value]++
		}
	}
	values := facetValuesOf(counts)
	slices.SortFunc(values, func(a, b FacetValue) int { return cmp.Compare(a.Value, b.Value) })
	if v.facets == nil {
		v.facets = make(map[string][]FacetValue)
	}
	v.facets[key] = values
	return values
}

// facetValues returns a page of the values of one dimension.
func (v *catalogView) facetValues(req FacetValuesRequest) (*FacetValuePage, error) {
	if !slices.ContainsFunc(v.dims, func(d SourceDimension) bool { return d.Key == req.Key }) {
		return nil, resourceError("INVALID_REQUEST", "The resource has no such dimension.")
	}
	values := v.valuesOf(req.Key)
	start := 0
	if req.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(req.Cursor)
		if err != nil {
			return nil, invalidCursor()
		}
		after := string(raw)
		start = sort.Search(len(values), func(i int) bool { return values[i].Value > after })
	}
	needle := foldNeedle(req.Text)
	limit := pageLimit(req.Limit)
	page := &FacetValuePage{}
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

// snapshot lists the sources a session snapshot carries: the whole catalog while it holds at
// most SnapshotWholeMax sources, otherwise the selected sources, those that hold a slot
// first, at most limit plus SnapshotSelectedExtra.
func (v *catalogView) snapshot(limit int) []SourceInfo {
	if v.live <= SnapshotWholeMax {
		out := make([]SourceInfo, 0, v.live)
		for i := range v.rows {
			if v.rows[i].info.State != StateRemoved {
				out = append(out, v.rows[i].info)
			}
		}
		return out
	}
	selected := make([]*row, 0, limit+SnapshotSelectedExtra)
	for i := range v.rows {
		if r := v.rows[i]; r.info.Selected && r.info.State != StateRemoved {
			selected = append(selected, r)
		}
	}
	slices.SortFunc(selected, func(a, b *row) int {
		if a.info.State.holdsSlot() != b.info.State.holdsSlot() {
			if a.info.State.holdsSlot() {
				return -1
			}
			return 1
		}
		return compareStreamingOrder(a.info.Pinned, a.rank, a.info.Ref, b.info.Pinned, b.rank, b.info.Ref)
	})
	if n := limit + SnapshotSelectedExtra; len(selected) > n {
		selected = selected[:n]
	}
	out := make([]SourceInfo, len(selected))
	for i, r := range selected {
		out[i] = r.info
	}
	return out
}

// compareStreamingOrder orders sources that compete for slots: pins first, then rank,
// lexicographically, then id and origin.
func compareStreamingOrder(aPinned bool, aRank []int64, aRef SourceRef, bPinned bool, bRank []int64, bRef SourceRef) int {
	if aPinned != bPinned {
		if aPinned {
			return -1
		}
		return 1
	}
	return cmp.Or(
		slices.Compare(aRank, bRank),
		cmp.Compare(aRef.ID, bRef.ID),
		cmp.Compare(aRef.Origin, bRef.Origin),
	)
}
