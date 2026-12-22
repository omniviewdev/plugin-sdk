package signalstest

import (
	"context"
	"math"
	"slices"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const (
	// queryDeadline is the deadline of the reads, the hub's for a metric read.
	queryDeadline = 5 * time.Second
	// rowsLimit is how many rows a read of rows asks for.
	rowsLimit = 10
	// notDescribed is the id of a signal that no catalog describes, which the kit asks every provider for.
	notDescribed = "signalstest.not_described"
	// later is how much later the second current read is than the first, in microseconds.
	later = int64(time.Hour / time.Microsecond)
	// The positions of the fields of the frames that the kit reads, which the kinds fix.
	subjectField, valueField, statusField, observedField = 0, 1, 2, 3
	timeField, bodyField, sourceField                    = 0, 1, 3
	tolerance                                            = 1e-9
)

// pair is a signal asked about one subject.
type pair struct {
	signal  string
	subject int
}

// answer is what a frame says of one pair.
type answer struct {
	status      signals.Status
	value       float64
	observed    int64
	hasObserved bool
	// frame and row locate it.
	frame *signals.Frame
	row   int
}

// queries runs the checks of a provider's calls: Describe and Query. It runs on one provider, which is the provider
// in the process or the client of its glue.
type queries struct {
	*reporter
	fx      *Fixtures
	p       signals.Provider
	catalog signals.Catalog
}

func (q *queries) run(ctx context.Context) {
	if !q.describe(ctx) {
		return
	}
	for _, at := range []int64{q.fx.At, q.fx.At + later} { // two instants: a time that is the call's would differ
		q.current(ctx, at)
	}
	q.series(ctx)
	q.rows(ctx)
}

// describe reads the catalog, and returns whether it is one that the other checks can go on with.
func (q *queries) describe(ctx context.Context) bool {
	catalog, err := q.p.Describe(ctx, signals.DescribeRequest{Connection: q.fx.Connection})
	if err != nil {
		q.add(RuleCatalog, "Describe failed, and the host would read it as %s", kindOf(err))
		return false
	}
	if err = catalog.Validate(); err != nil {
		q.refused("the catalog", err, RuleCatalog)
		return false
	}
	q.catalog = catalog
	return true
}

// covered returns the descriptors of a kind and, for each, the subjects of the fixtures that it applies to.
func (q *queries) covered(kind signals.Kind) []signals.Descriptor {
	var out []signals.Descriptor
	for i := range q.catalog.Descriptors {
		d := q.catalog.Descriptors[i]
		if d.Kind == kind && slices.ContainsFunc(q.fx.Subjects, func(s signals.QuerySubject) bool {
			return d.Applies.Covers(s.Subject)
		}) {
			out = append(out, d)
		}
	}
	return out
}

// described reports whether the catalog describes the signal.
func (q *queries) described(id string) bool {
	return slices.ContainsFunc(q.catalog.Descriptors, func(d signals.Descriptor) bool { return d.ID == id })
}

func ids(ds []signals.Descriptor) []string {
	out := make([]string, len(ds))
	for i := range ds {
		out[i] = ds[i].ID
	}
	return out
}

func (f *Fixtures) request(ids []string, window signals.ReadWindow) signals.QueryRequest {
	return signals.QueryRequest{
		Connection: f.Connection, Subjects: f.Subjects, Signals: ids, Window: window, Deadline: queryDeadline,
	}
}

// ask makes a read, and returns the response when it is one that the SDK accepts.
func (q *queries) ask(ctx context.Context, request signals.QueryRequest) (signals.QueryResponse, bool) {
	response, err := q.p.Query(ctx, request)
	if err != nil {
		q.add(RuleAnswer, "Query failed, and the host would read it as %s", kindOf(err))
		return response, false
	}
	return response, q.valid(response)
}

// valid checks the response frame by frame, and then as a whole, which holds its bytes to the budget of a response.
func (q *queries) valid(response signals.QueryResponse) bool {
	ok := true
	for i := range response.Frames {
		if err := response.Frames[i].Validate(nil); err != nil {
			q.refused("a frame", err, RuleFrame)
			ok = false
		}
	}
	if ok {
		if err := response.Validate(); err != nil {
			q.refused("the response", err, RuleFrame)
			ok = false
		}
	}
	return ok
}

// subjectIndex returns the index in the fixtures of the subject that an entry of a frame's table names.
func (q *queries) subjectIndex(e *signals.SubjectEntry) (int, bool) {
	want := identity(e.PluginID, e.Subject)
	for i := range q.fx.Subjects {
		if identity(q.fx.Subjects[i].PluginID, q.fx.Subjects[i].Subject) == want {
			return i, true
		}
	}
	return 0, false
}

// identity is what tells a subject from another: its plugin, route, address, incarnation and part.
func identity(pluginID string, s resourcev2.Subject) string {
	key := pluginID + "|" + s.Route.Connection
	if ref := s.Reference; ref != nil {
		address, _ := resourcev2.AddressKey(ref.Address)
		key += "|" + address
		if ref.Incarnation != nil {
			key += "|" + *ref.Incarnation
		}
	}
	if s.Part != nil {
		key += "|" + s.Part.Kind + "/" + s.Part.Name
	}
	return key
}

// answers is what the frames of a response say: the answers by pair, and the statuses of the frames that answer by a
// status alone.
type answers struct {
	pairs    map[pair][]answer
	statuses []signals.Status
}

// read collects the answers of the frames, and reports a frame that is not an answer to what was asked.
func (q *queries) read(response signals.QueryResponse, asked []string, kind signals.Kind) answers {
	out := answers{pairs: map[pair][]answer{}}
	for i := range response.Frames {
		f := &response.Frames[i]
		if f.Meta.Kind != kind {
			q.add(RuleFrame, "a frame of kind %s answers a read of kind %s", quote(string(f.Meta.Kind)), kind)
			continue
		}
		if f.Meta.Status != signals.StatusOK {
			out.statuses = append(out.statuses, f.Meta.Status)
			continue
		}
		switch kind {
		case signals.KindNumeric:
			q.numericRows(f, asked, &out)
		case signals.KindSeries:
			q.seriesFrame(f, asked, &out)
		case signals.KindLogs, signals.KindEvents:
		}
	}
	return out
}

func (q *queries) signalOf(name string, asked []string) bool {
	if name == notDescribed && !q.described(name) {
		return true // checked by the caller: a value for it is the violation
	}
	if !slices.Contains(asked, name) {
		q.add(RuleFrame, "a frame answers the signal %s, which was not asked for", quote(name))
		return false
	}
	return true
}

func (q *queries) numericRows(f *signals.Frame, asked []string, out *answers) {
	name := f.Fields[valueField].Name
	if !q.signalOf(name, asked) {
		return
	}
	value, status, observed := &f.Fields[valueField], &f.Fields[statusField], &f.Fields[observedField]
	for row, ref := range f.Fields[subjectField].Refs {
		i, ok := q.subjectIndex(&f.Meta.Subjects[ref])
		if !ok {
			q.add(RuleFrame, "a frame names a subject that was not asked about")
			continue
		}
		a := answer{
			status: signals.StatusFromCode(int(status.Codes[row])), frame: f, row: row,
			observed: observed.Times[row], hasObserved: !observed.IsNull(row),
		}
		if !value.IsNull(row) {
			a.value = value.Numbers[row]
		}
		out.pairs[pair{name, i}] = append(out.pairs[pair{name, i}], a)
	}
}

func (q *queries) seriesFrame(f *signals.Frame, asked []string, out *answers) {
	name := f.Fields[valueField].Name
	if !q.signalOf(name, asked) {
		return
	}
	if len(f.Meta.Subjects) != 1 {
		return // Validate holds a series to one subject
	}
	i, ok := q.subjectIndex(&f.Meta.Subjects[0])
	if !ok {
		q.add(RuleFrame, "a frame names a subject that was not asked about")
		return
	}
	out.pairs[pair{name, i}] = append(out.pairs[pair{name, i}], answer{status: signals.StatusOK, frame: f})
}

// numberFor returns the fixture that says what the source holds for a pair.
func (q *queries) numberFor(p pair) (Number, bool) {
	for _, n := range q.fx.Numbers {
		if n.Signal == p.signal && n.Subject == p.subject {
			return n, true
		}
	}
	return Number{}, false
}

// current reads the current value of every described numeric signal for every subject that it applies to, and asks for
// a signal that the catalog does not describe as well.
func (q *queries) current(ctx context.Context, at int64) {
	numeric := q.covered(signals.KindNumeric)
	if len(numeric) == 0 {
		return
	}
	asked := append(ids(numeric), notDescribed)
	response, ok := q.ask(ctx, q.fx.request(asked, signals.ReadWindow{Current: &signals.CurrentRead{At: at}}))
	if !ok {
		return
	}
	got := q.read(response, asked, signals.KindNumeric)
	q.undescribed(got)
	q.pairsAnswered(numeric, got, signals.KindNumeric)
	for p, as := range got.pairs {
		if len(as) != 1 {
			continue
		}
		if n, held := q.numberFor(p); held {
			q.number(p, n, as[0])
		}
	}
}

// undescribed reports a value for a signal that the catalog does not describe.
func (q *queries) undescribed(got answers) {
	for p, as := range got.pairs {
		for _, a := range as {
			if !q.described(p.signal) && a.status == signals.StatusOK {
				q.add(RuleUndescribed, "a value for the signal %s, which the catalog does not describe", quote(p.signal))
			}
		}
	}
}

// pairsAnswered checks that every pair of a described signal and a subject that it covers is answered once, by a value
// or by a status: a status frame of the kind answers the pairs that no other frame names.
func (q *queries) pairsAnswered(ds []signals.Descriptor, got answers, kind signals.Kind) {
	for _, d := range ds {
		for i, s := range q.fx.Subjects {
			if !d.Applies.Covers(s.Subject) {
				continue
			}
			switch n := len(got.pairs[pair{d.ID, i}]); {
			case n == 0 && len(got.statuses) == 0:
				q.add(RulePair, "the signal %s is not answered for subject %d, by a value or by a status", quote(d.ID), i)
			case n > 1 && kind == signals.KindNumeric:
				q.add(RulePair, "the signal %s is answered %d times for subject %d", quote(d.ID), n, i)
			case n > signals.MaxSeriesPerSubject:
				q.add(RuleBudget, "the signal %s has more series for subject %d than a subject may have", quote(d.ID), i)
			}
		}
	}
}

// number compares the answer for a pair with what the source holds.
func (q *queries) number(p pair, want Number, a answer) {
	switch {
	case want.Gap && a.status == signals.StatusOK && a.value == 0:
		q.add(RuleGap, "a zero stands for the gap of signal %s at subject %d", quote(p.signal), p.subject)
		return
	case want.Gap && a.status == signals.StatusOK:
		q.add(RuleValue, "a value is given for the gap of signal %s at subject %d", quote(p.signal), p.subject)
		return
	case want.Gap:
		return
	case a.status != signals.StatusOK:
		q.add(RuleValue, "signal %s at subject %d has status %s where the source holds a value",
			quote(p.signal), p.subject, a.status)
		return
	case math.Abs(a.value-want.Value) > tolerance:
		q.add(RuleValue, "signal %s at subject %d has not the value that the source holds", quote(p.signal), p.subject)
	}
	if want.ObservedAt != 0 && (!a.hasObserved || a.observed != want.ObservedAt) {
		q.add(RuleObservedAt, "signal %s at subject %d is not observed when its source says", quote(p.signal), p.subject)
	}
}

// series reads the range of every described series for every subject that it applies to, twice, and compares the
// points with the source's and the labels of the two reads with each other.
func (q *queries) series(ctx context.Context) {
	ds := q.covered(signals.KindSeries)
	if len(ds) == 0 {
		return
	}
	if q.fx.Window.Step <= 0 {
		q.add(RuleFixtures, "the catalog describes a series, and Fixtures.Window is not set")
		return
	}
	asked := ids(ds)
	window := q.fx.Window
	request := q.fx.request(asked, signals.ReadWindow{Range: &window})
	var first map[pair][][]signals.Label
	for read := range 2 {
		response, ok := q.ask(ctx, request)
		if !ok {
			return
		}
		got := q.read(response, asked, signals.KindSeries)
		q.pairsAnswered(ds, got, signals.KindSeries)
		points := 0
		labels := map[pair][][]signals.Label{}
		for p, as := range got.pairs {
			for _, a := range as {
				points += a.frame.Rows
				labels[p] = append(labels[p], a.frame.Fields[valueField].Labels)
			}
			if read == 0 {
				q.points(p, as[0].frame)
			}
		}
		if points > signals.MaxPoints {
			q.add(RuleBudget, "the series of the response hold more points than a read may")
		}
		if read == 0 {
			first = labels
		} else if !sameLabels(first, labels) {
			q.add(RuleLabels, "the labels of a series are not the same in two reads of the same source")
		}
	}
}

func sameLabels(a, b map[pair][][]signals.Label) bool {
	if len(a) != len(b) {
		return false
	}
	for p, as := range a {
		bs := b[p]
		if len(as) != len(bs) {
			return false
		}
		for i := range as {
			if !slices.Equal(as[i], bs[i]) {
				return false
			}
		}
	}
	return true
}

// points compares a series with the points that the source holds of it.
func (q *queries) points(p pair, f *signals.Frame) {
	var want *SeriesPoints
	for i := range q.fx.Series {
		if q.fx.Series[i].Signal == p.signal && q.fx.Series[i].Subject == p.subject {
			want = &q.fx.Series[i]
		}
	}
	if want == nil {
		return
	}
	if want.ObservedAt != 0 && (f.Meta.ObservedAt == nil || *f.Meta.ObservedAt != want.ObservedAt) {
		q.add(RuleObservedAt, "series %s at subject %d is not observed when its source says", quote(p.signal), p.subject)
	}
	value := &f.Fields[valueField]
	for _, point := range want.Points {
		row := rowAt(f, point.At)
		has := row >= 0 && !value.IsNull(row)
		switch {
		case point.Gap && has && value.Numbers[row] == 0:
			q.add(RuleGap, "a zero stands for a gap of series %s at subject %d", quote(p.signal), p.subject)
		case point.Gap && has:
			q.add(RuleValue, "a value is given for a gap of series %s at subject %d", quote(p.signal), p.subject)
		case !point.Gap && !has:
			q.add(RuleValue, "series %s at subject %d lacks a point that the source holds", quote(p.signal), p.subject)
		case !point.Gap && math.Abs(value.Numbers[row]-point.Value) > tolerance:
			q.add(RuleValue, "series %s at subject %d has not the value that the source holds", quote(p.signal), p.subject)
		}
	}
}

// rowAt returns the row of a series that is at the instant, or -1.
func rowAt(f *signals.Frame, at int64) int {
	for i := range f.Rows {
		if f.Fields[timeField].TimeAt(i) == at {
			return i
		}
	}
	return -1
}

// rows reads the rows of every described logs and events signal, newest first and oldest first.
func (q *queries) rows(ctx context.Context) {
	for _, kind := range []signals.Kind{signals.KindLogs, signals.KindEvents} {
		for _, d := range q.covered(kind) {
			for _, order := range []signals.Order{signals.OrderNewestFirst, signals.OrderOldestFirst} {
				read := signals.ReadWindow{Rows: &signals.RowsRead{
					Since: q.fx.At - later, Until: q.fx.At, Limit: rowsLimit, Order: order,
				}}
				response, ok := q.ask(ctx, q.fx.request([]string{d.ID}, read))
				if !ok {
					continue
				}
				q.checkRows(response, kind, order)
			}
		}
	}
}

// checkRows holds the rows of a read to the limit that was asked, and to the order that was asked: for each source of
// a logs read, and for the events as a whole.
func (q *queries) checkRows(response signals.QueryResponse, kind signals.Kind, order signals.Order) {
	total := 0
	last := map[uint32]int64{}
	for i := range response.Frames {
		f := &response.Frames[i]
		if f.Meta.Kind != kind {
			q.add(RuleFrame, "a frame of kind %s answers a read of kind %s", quote(string(f.Meta.Kind)), kind)
			continue
		}
		if f.Meta.Status != signals.StatusOK {
			continue
		}
		total += f.Rows
		for row := range f.Rows {
			key := uint32(0)
			if kind == signals.KindLogs {
				key = f.Fields[sourceField].Refs[row]
			}
			at := f.Fields[timeField].Times[row]
			if previous, held := last[key]; held &&
				((order == signals.OrderNewestFirst && at > previous) || (order == signals.OrderOldestFirst && at < previous)) {
				q.add(RuleSort, "the rows of a read of %s are not in the order that was asked, %s", kind, order)
				return
			}
			last[key] = at
		}
	}
	if total > rowsLimit {
		q.add(RuleBudget, "a read of rows with a limit of %d answers %d rows", rowsLimit, total)
	}
}
