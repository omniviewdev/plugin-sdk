package signals

import (
	"time"

	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// ToProto returns the message of the request. A request is sent after Validate accepts it, and a window that holds more
// than one read is not one: the message holds one member of a oneof, and ToProto keeps the first of the three.
func (r QueryRequest) ToProto() *signalspb.QueryRequest {
	return &signalspb.QueryRequest{
		Connection: r.Connection,
		Subjects:   querySubjectsToProto(r.Subjects),
		Signals:    r.Signals,
		Window:     readWindowToProto(&r.Window),
		Recipes:    recipesToProto(r.Recipes),
		DeadlineNs: int64(r.Deadline),
		Datasource: r.Datasource,
	}
}

func querySubjectsToProto(subjects []QuerySubject) []*signalspb.QuerySubject {
	if len(subjects) == 0 {
		return nil
	}
	out := make([]*signalspb.QuerySubject, len(subjects))
	for i := range subjects {
		out[i] = querySubjectToProto(&subjects[i])
	}
	return out
}

func querySubjectToProto(s *QuerySubject) *signalspb.QuerySubject {
	return &signalspb.QuerySubject{PluginId: s.PluginID, Subject: subjectToProto(&s.Subject)}
}

func readWindowToProto(w *ReadWindow) *signalspb.ReadWindow {
	out := &signalspb.ReadWindow{}
	switch {
	case w.Current != nil:
		out.Read = &signalspb.ReadWindow_Current{Current: &signalspb.CurrentRead{
			At: w.Current.At, MaxSampleAgeNs: int64(w.Current.MaxSampleAge),
		}}
	case w.Range != nil:
		out.Read = &signalspb.ReadWindow_Range{Range: windowToProto(w.Range)}
	case w.Rows != nil:
		rows := &signalspb.RowsRead{
			Since: w.Rows.Since, Until: w.Rows.Until, Limit: int64(w.Rows.Limit), Cursor: w.Rows.Cursor,
			Order: orderToProto(w.Rows.Order),
		}
		if w.Rows.Selection != nil {
			rows.Selection = w.Rows.Selection.ToProto()
		}
		out.Read = &signalspb.ReadWindow_Rows{Rows: rows}
	}
	return out
}

func orderToProto(o Order) signalspb.Order {
	switch o {
	case OrderNewestFirst:
		return signalspb.Order_ORDER_NEWEST_FIRST
	case OrderOldestFirst:
		return signalspb.Order_ORDER_OLDEST_FIRST
	default:
		return signalspb.Order_ORDER_UNSPECIFIED
	}
}

// orderFromProto returns the order of a number, and no order for one that this version has no word for.
func orderFromProto(o signalspb.Order) Order {
	switch o {
	case signalspb.Order_ORDER_NEWEST_FIRST:
		return OrderNewestFirst
	case signalspb.Order_ORDER_OLDEST_FIRST:
		return OrderOldestFirst
	case signalspb.Order_ORDER_UNSPECIFIED:
		return ""
	default:
		return ""
	}
}

func recipesToProto(recipes []Recipe) []*signalspb.Recipe {
	if len(recipes) == 0 {
		return nil
	}
	out := make([]*signalspb.Recipe, len(recipes))
	for i := range recipes {
		out[i] = recipeToProto(&recipes[i])
	}
	return out
}

// QueryRequestFromProto returns the request that a message holds. It is what the host sent, and the plugin validates it
// before any provider code runs.
func QueryRequestFromProto(m *signalspb.QueryRequest) (QueryRequest, error) {
	return lift(queryRequestFromProto(m))
}

func queryRequestFromProto(m *signalspb.QueryRequest) (QueryRequest, *Error) {
	if m == nil {
		return QueryRequest{}, refuseNoMessage("request")
	}
	switch {
	case len(m.GetSubjects()) > MaxSubjects:
		return QueryRequest{}, refuseCount("subjects")
	case len(m.GetSignals()) > MaxSignals:
		return QueryRequest{}, refuseCount("signals")
	case len(m.GetRecipes()) > MaxRecipes:
		return QueryRequest{}, refuseCount("recipes")
	}
	if holdsNil(m.GetSubjects()) || holdsNil(m.GetRecipes()) {
		return QueryRequest{}, refuseNilElement()
	}
	subjects, err := querySubjectsFromProto(m.GetSubjects())
	if err != nil {
		return QueryRequest{}, err
	}
	recipes, err := recipesFromProto(m.GetRecipes())
	if err != nil {
		return QueryRequest{}, err
	}
	window, err := readWindowFromProto(m.GetWindow())
	if err != nil {
		return QueryRequest{}, err
	}
	return QueryRequest{
		Connection: m.GetConnection(),
		Subjects:   subjects,
		Signals:    nilIfNoStrings(m.GetSignals()),
		Window:     window,
		Recipes:    recipes,
		Deadline:   time.Duration(m.GetDeadlineNs()),
		Datasource: m.GetDatasource(),
	}, nil
}

func nilIfNoStrings(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func querySubjectsFromProto(subjects []*signalspb.QuerySubject) ([]QuerySubject, *Error) {
	if len(subjects) == 0 {
		return nil, nil
	}
	out := make([]QuerySubject, len(subjects))
	for i, s := range subjects {
		var err *Error
		if out[i], err = querySubjectFromProto(s); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// querySubjectFromProto reads a subject that a request names. The scope of its address is checked before it is made.
func querySubjectFromProto(m *signalspb.QuerySubject) (QuerySubject, *Error) {
	if len(m.GetSubject().GetReference().GetAddress().GetScope()) > MaxSubjectScope {
		return QuerySubject{}, refuseWire("", NoRow, "the address of a subject has more scope entries than the cap allows")
	}
	return QuerySubject{PluginID: m.GetPluginId(), Subject: subjectFromProto(m.GetSubject())}, nil
}

func readWindowFromProto(m *signalspb.ReadWindow) (ReadWindow, *Error) {
	switch read := m.GetRead().(type) {
	case *signalspb.ReadWindow_Current:
		return ReadWindow{Current: &CurrentRead{
			At: read.Current.GetAt(), MaxSampleAge: time.Duration(read.Current.GetMaxSampleAgeNs()),
		}}, nil
	case *signalspb.ReadWindow_Range:
		return ReadWindow{Range: windowFromProto(read.Range)}, nil
	case *signalspb.ReadWindow_Rows:
		rows := read.Rows
		out := &RowsRead{
			Since: rows.GetSince(), Until: rows.GetUntil(), Limit: intOf(rows.GetLimit()), Cursor: rows.GetCursor(),
			Order: orderFromProto(rows.GetOrder()),
		}
		if rows.GetSelection() != nil {
			selection, err := selectionFromProto(rows.GetSelection())
			if err != nil {
				return ReadWindow{}, err
			}
			out.Selection = &selection
		}
		return ReadWindow{Rows: out}, nil
	default:
		return ReadWindow{}, nil
	}
}

func recipesFromProto(recipes []*signalspb.Recipe) ([]Recipe, *Error) {
	if len(recipes) == 0 {
		return nil, nil
	}
	out := make([]Recipe, len(recipes))
	for i, m := range recipes {
		recipe, err := recipeFromProto(m)
		if err != nil {
			return nil, err
		}
		if recipe != nil {
			out[i] = *recipe
		}
	}
	return out, nil
}

// ToProto returns the message of the response: its frames, each as Frame.ToProto makes it.
func (r QueryResponse) ToProto() *signalspb.QueryResponse {
	out := &signalspb.QueryResponse{NextCursor: r.NextCursor}
	if len(r.Frames) > 0 {
		out.Frames = make([]*signalspb.Frame, len(r.Frames))
		for i := range r.Frames {
			out.Frames[i] = r.Frames[i].ToProto()
		}
	}
	return out
}

// QueryResponseFromProto returns the response that a message holds. It is what a plugin sent. Each frame is read by
// FromProto, which checks its counts against the caps before it allocates, and the bytes of the frames are added up as
// they are read, so that a response that holds more than MaxResponseBytes is refused with RuleSize at the frame that
// takes it past, and the frames after it are never read. The frames are not validated: the host does that with the
// request that they answer.
func QueryResponseFromProto(m *signalspb.QueryResponse) (QueryResponse, error) {
	return lift(queryResponseFromProto(m))
}

func queryResponseFromProto(m *signalspb.QueryResponse) (QueryResponse, *Error) {
	if m == nil {
		return QueryResponse{}, refuseNoMessage("response")
	}
	if len(m.GetFrames()) > MaxResponseFrames {
		return QueryResponse{}, refuseCount("frames")
	}
	out := QueryResponse{NextCursor: m.GetNextCursor()}
	if len(m.GetFrames()) == 0 {
		return out, nil
	}
	out.Frames = make([]Frame, 0, len(m.GetFrames()))
	size := 0
	for _, msg := range m.GetFrames() {
		frame, err := frameFromProto(msg)
		if err != nil {
			return QueryResponse{}, err
		}
		if size += frameSize(&frame); size > MaxResponseBytes {
			return QueryResponse{}, refuseFrame(RuleSize, "the frames of the response hold more bytes than the cap allows")
		}
		out.Frames = append(out.Frames, frame)
	}
	return out, nil
}
