package signalstest

import (
	"context"
	"fmt"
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
	q.fixturesDescribed()
	for _, at := range []int64{q.fx.At, q.fx.At + later} { // two instants: a time that is the call's would differ
		q.current(ctx, at)
	}
	q.series(ctx)
	q.rows(ctx)
	q.evaluate(ctx)
}

// describe reads the catalog, and returns whether it is one that the other checks can go on with.
func (q *queries) describe(ctx context.Context) bool {
	catalog, err := q.p.Describe(ctx, signals.DescribeRequest{Connection: q.fx.Connection})
	if err != nil {
		q.add(RuleCatalog, "Describe failed, and the host would read it as %s", kindOf(err))
		return false
	}
	if err = catalog.ValidatePublished(); err != nil {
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
	r, returned := q.guarded(ctx, request)
	if !returned {
		return r.response, false
	}
	if r.err != nil {
		q.add(RuleAnswer, "Query failed, and the host would read it as %s", kindOf(r.err))
		return r.response, false
	}
	return r.response, q.valid(r.response)
}

type reply struct {
	response signals.QueryResponse
	err      error
}

// guarded makes a read in a goroutine, and waits for it to return. Past patience it cancels the context of the read and
// waits again: a read that returns then did not stop by itself, and one that never returns ignores its context. Either
// is the rule shape, for the shape of the read. It reports whether the read returned in time.
func (q *queries) guarded(ctx context.Context, request signals.QueryRequest) (reply, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan reply, 1)
	go func() {
		response, err := q.p.Query(ctx, request)
		done <- reply{response, err}
	}()
	timer := time.NewTimer(patience)
	defer timer.Stop()
	select {
	case r := <-done:
		return r, true
	case <-timer.C:
	}
	cancel()
	timer.Reset(patience)
	select {
	case <-done:
		q.add(RuleShape, "%s did not return until its context was cancelled", shapeOf(request))
	case <-timer.C:
		q.add(RuleShape, "%s did not return, and did not stop when its context was cancelled", shapeOf(request))
	}
	return reply{}, false
}

// shapeOf says what shape of read a request is.
func shapeOf(r signals.QueryRequest) string {
	switch w := r.Window; {
	case w.Current != nil:
		return "a read of current values"
	case w.Range != nil && w.Range.Step > 0:
		return "a read of a series on a grid"
	case w.Range != nil:
		return "a read of the raw samples of a series"
	}
	return "a read of rows"
}

// name says which signal an id is, by its place in the catalog: the id is the provider's own text, and a failure holds
// none of it.
func (q *queries) name(id string) string {
	if i := slices.IndexFunc(q.catalog.Descriptors, func(d signals.Descriptor) bool { return d.ID == id }); i >= 0 {
		return fmt.Sprintf("signal %d of the catalog", i)
	}
	return "a signal that the catalog does not describe"
}

// kindWord says a kind that a frame has, which Validate has held to the kinds there are.
func kindWord(k signals.Kind) string {
	if k.Code() == 0 {
		return "no kind"
	}
	return string(k)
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
			q.add(RuleFrame, "a frame of kind %s answers a read of kind %s", kindWord(f.Meta.Kind), kind)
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
		q.add(RuleFrame, "a frame answers a signal that was not asked for")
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

// fixturesDescribed reports a signal of the fixtures that the catalog does not describe: the source holds a value of a
// signal that the provider does not say it serves.
func (q *queries) fixturesDescribed() {
	for _, n := range q.fx.Numbers {
		if !q.described(n.Signal) {
			q.add(RuleCatalog, "the catalog does not describe a signal that the fixtures say the source holds")
		}
	}
	for _, s := range q.fx.Series {
		if !q.described(s.Signal) {
			q.add(RuleCatalog, "the catalog does not describe a series that the fixtures say the source holds")
		}
	}
}

// current reads the current value of every described numeric signal for every subject that it applies to, in requests
// that hold as many signals as a request may, and then asks for a signal that the catalog does not describe, in a
// request of its own: a status for it must not stand for the answer to another signal.
func (q *queries) current(ctx context.Context, at int64) {
	read := signals.ReadWindow{Current: &signals.CurrentRead{At: at}}
	for batch := range slices.Chunk(q.covered(signals.KindNumeric), signals.MaxSignals) {
		asked := ids(batch)
		response, ok := q.ask(ctx, q.fx.request(asked, read))
		if !ok {
			continue
		}
		got := q.read(response, asked, signals.KindNumeric)
		q.pairsAnswered(batch, got, signals.KindNumeric)
		for _, n := range q.fx.Numbers {
			if slices.Contains(asked, n.Signal) {
				q.number(pair{n.Signal, n.Subject}, n, got.pairs[pair{n.Signal, n.Subject}])
			}
		}
	}
	if len(q.covered(signals.KindNumeric)) == 0 {
		return
	}
	asked := []string{notDescribed}
	if response, ok := q.ask(ctx, q.fx.request(asked, read)); ok {
		q.undescribed(q.read(response, asked, signals.KindNumeric))
	}
}

// undescribed reports a value for a signal that the catalog does not describe.
func (q *queries) undescribed(got answers) {
	for p, as := range got.pairs {
		for _, a := range as {
			if !q.described(p.signal) && a.status == signals.StatusOK {
				q.add(RuleUndescribed, "a value is given for a signal that the catalog does not describe")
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
				q.add(RulePair, "%s is not answered for subject %d, by a value or by a status", q.name(d.ID), i)
			case n > 1 && kind == signals.KindNumeric:
				q.add(RulePair, "%s is answered %d times for subject %d", q.name(d.ID), n, i)
			case n > signals.MaxSeriesPerSubject:
				q.add(RuleBudget, "%s has more series for subject %d than a subject may have", q.name(d.ID), i)
			}
		}
	}
}

// number compares the answers for a pair with what the source holds: a value that the source holds is answered, with
// the value and the time that it has, and a gap is a status, never a value.
func (q *queries) number(p pair, want Number, answers []answer) {
	if len(answers) != 1 { // more than one is the rule pair, which pairsAnswered reports
		if len(answers) == 0 && !want.Gap {
			q.add(RuleValue, "%s has no answer for subject %d, where the source holds a value", q.name(p.signal), p.subject)
		}
		return
	}
	a := answers[0]
	switch {
	case want.Gap && a.status == signals.StatusOK && a.value == 0:
		q.add(RuleGap, "a zero stands for the gap of %s at subject %d", q.name(p.signal), p.subject)
		return
	case want.Gap && a.status == signals.StatusOK:
		q.add(RuleValue, "a value is given for the gap of %s at subject %d", q.name(p.signal), p.subject)
		return
	case want.Gap:
		return
	case a.status != signals.StatusOK:
		q.add(RuleValue, "%s at subject %d has status %s where the source holds a value",
			q.name(p.signal), p.subject, a.status)
		return
	case math.Abs(a.value-want.Value) > tolerance:
		q.add(RuleValue, "%s at subject %d has not the value that the source holds", q.name(p.signal), p.subject)
	}
	if want.ObservedAt != 0 && (!a.hasObserved || a.observed != want.ObservedAt) {
		q.add(RuleObservedAt, "%s at subject %d is not observed when its source says", q.name(p.signal), p.subject)
	}
}

// series reads the range of every described series for every subject that it applies to, in each shape that a series
// claims: on the grid of the window, and as raw samples, a window with no step. It reads each twice, and compares the
// points with the source's and the labels of the two reads with each other.
func (q *queries) series(ctx context.Context) {
	all := q.covered(signals.KindSeries)
	if len(all) == 0 {
		return
	}
	if q.fx.Window.Step <= 0 {
		q.add(RuleFixtures, "the catalog describes a series, and Fixtures.Window is not set")
		return
	}
	raw := signals.Window{From: q.fx.Window.From, To: q.fx.Window.To}
	for _, window := range []signals.Window{q.fx.Window, raw} {
		for batch := range slices.Chunk(all, signals.MaxSignals) {
			q.seriesIn(ctx, batch, window)
		}
	}
}

func (q *queries) seriesIn(ctx context.Context, ds []signals.Descriptor, window signals.Window) {
	asked := ids(ds)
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
		}
		if read == 0 {
			q.fixturePoints(asked, got)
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

// fixturePoints holds each series that the fixtures say the source holds to its points: a series that is not answered
// is the rule value.
func (q *queries) fixturePoints(asked []string, got answers) {
	for _, s := range q.fx.Series {
		if !slices.Contains(asked, s.Signal) {
			continue
		}
		p := pair{s.Signal, s.Subject}
		if len(got.pairs[p]) == 0 {
			q.add(RuleValue, "%s has no series for subject %d, where the source holds one", q.name(s.Signal), s.Subject)
			continue
		}
		q.points(p, got.pairs[p][0].frame)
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
		q.add(RuleObservedAt, "series of %s at subject %d is not observed when its source says", q.name(p.signal), p.subject)
	}
	value := &f.Fields[valueField]
	for _, point := range want.Points {
		row := rowAt(f, point.At)
		has := row >= 0 && !value.IsNull(row)
		switch {
		case point.Gap && has && value.Numbers[row] == 0:
			q.add(RuleGap, "a zero stands for a gap of the series of %s at subject %d", q.name(p.signal), p.subject)
		case point.Gap && has:
			q.add(RuleValue, "a value is given for a gap of the series of %s at subject %d", q.name(p.signal), p.subject)
		case !point.Gap && !has:
			q.add(RuleValue, "the series of %s at subject %d lacks a point that the source holds", q.name(p.signal), p.subject)
		case !point.Gap && math.Abs(value.Numbers[row]-point.Value) > tolerance:
			q.add(RuleValue, "the series of %s at subject %d has not the value that the source holds",
				q.name(p.signal), p.subject)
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
			if d.SelectsRows {
				q.selection(ctx, d.ID)
			}
		}
	}
}

// selection reads the rows of no source: a provider that does not heed the selection answers with lines.
func (q *queries) selection(ctx context.Context, signal string) {
	read := signals.ReadWindow{Rows: &signals.RowsRead{
		Since: q.fx.At - later, Until: q.fx.At, Limit: rowsLimit, Order: signals.OrderNewestFirst,
		Selection: &signals.Selection{},
	}}
	response, _ := q.ask(ctx, q.fx.request([]string{signal}, read))
	for i := range response.Frames {
		if response.Frames[i].Rows > 0 {
			q.add(RuleSelection, "a read of %s that selects no source answers lines", q.name(signal))
			return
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
			q.add(RuleFrame, "a frame of kind %s answers a read of kind %s", kindWord(f.Meta.Kind), kind)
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
