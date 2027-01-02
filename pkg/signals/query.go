package signals

import (
	"slices"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// QuerySubject is a subject that a query asks about, and the plugin that owns it. It is a SubjectEntry before the entry
// is numbered and keyed: a provider's frames name it again, and admission matches what they name to what was asked.
type QuerySubject struct {
	// PluginID is the plugin that owns the subject. It is not empty and at most MaxIDBytes.
	PluginID string
	// Subject is the resource, the part of it and the route that reaches it, or the connection alone. Its route names the
	// connection of the query.
	Subject resourcev2.Subject
}

// CurrentRead asks for the value of each signal as of an instant.
type CurrentRead struct {
	// At is the instant, in microseconds.
	At int64
	// MaxSampleAge is how far before At the sample that answers may be. A sample that is older is a missing value, and
	// not an answer. It is zero or at most MaxInterval, and zero says that the source's own freshness rule applies.
	MaxSampleAge time.Duration
}

// Order is the order of the rows of a read of rows.
type Order string

const (
	// OrderNewestFirst is the newest row first, which is the order of an events frame.
	OrderNewestFirst Order = "newestFirst"
	// OrderOldestFirst is the oldest row first, which is the order of a log that is read forward.
	OrderOldestFirst Order = "oldestFirst"
)

// RowsRead asks for the rows of logs or events in a span of time.
type RowsRead struct {
	// Since is the start of the span, in microseconds, and zero for no start.
	Since int64
	// Until is the end of the span, in microseconds, and zero for no end. It is not before Since.
	Until int64
	// Limit is the most rows that the answer holds, from 1 to MaxRows.
	Limit int
	// Cursor continues an earlier read of the same query: it is what the provider gave as NextCursor. It is text of at
	// most MaxCursorBytes that means nothing to the host, and empty for the first page.
	Cursor string
	// Order is the order of the rows.
	Order Order
	// Selection says which sources of a logs signal are read, as the selection of a session does, and its limit is how
	// many of them at most. Nil reads the sources of the default rule, or all of them when none is in it. A host gives
	// one only for a signal whose descriptor says SelectsRows.
	Selection *Selection
}

// ReadWindow says what a query reads: exactly one of its members is set.
type ReadWindow struct {
	// Current is a read of each signal as of an instant, answered by a numeric frame.
	Current *CurrentRead
	// Range is a read of each signal over a span of time, answered by series frames. A step above zero asks for points
	// on the grid From+n*Step, and the span holds at most MaxPoints of them. A step of zero asks for the source's own
	// points.
	Range *Window
	// Rows is a read of rows, answered by a logs frame or an events frame.
	Rows *RowsRead
}

// QueryRequest asks a provider for the frames of some signals of some subjects of one connection. The host sends the
// request that Validate accepts, and a provider answers every pair of a subject and a signal with a value or with a
// status.
type QueryRequest struct {
	// Connection is the connection that the subjects are reached through. It is not empty and at most MaxIDBytes.
	Connection string
	// Subjects are what is asked about: from one to MaxSubjects, each of the connection, none repeated.
	Subjects []QuerySubject
	// Signals are the ids of the signals that are asked for: from one to MaxSignals, none repeated, each in the grammar
	// of a signal id (Descriptor.ID).
	Signals []string
	// Window says what is read.
	Window ReadWindow
	// Recipes are the recipes of owners that the provider evaluates, at most MaxRecipes and MaxRecipesBytes, and the
	// provider reads them and the host does not. Each defines one of Signals, which its ID names, and no two name one:
	// a signal with no recipe is one that the provider serves itself. A request with no datasource and no unit of a
	// recipe may be from a host of before this rule (ValidatePublished).
	Recipes []Recipe
	// Datasource names the datasource that evaluates the recipes: the DatasourceUID of the source of the evaluator that
	// is asked, and empty only for the evaluator whose source has none. The frames of the answer say that evaluator's
	// source, and no other's. A request with a datasource has a recipe. It is at most MaxDatasourceIDBytes. A client
	// sends it only to a plugin whose catalog lists an evaluator.
	Datasource string
	// Deadline is how long the provider has, from when it takes the request. It is above zero and at most MaxDeadline.
	// At the deadline the provider returns the frames that it has, and a status of failed for the rest. The host
	// enforces it too, and drops what comes after it.
	Deadline time.Duration
}

// Validate checks the request against its caps, and returns the first refusal as an *Error, or nil. The rule is
// RuleRequest for a connection, a count or a repeat, RuleSubjectEntry for a subject that is not valid or is of another
// connection, RuleFieldName for the id of a signal, RuleWindow, RuleCursor, RuleRecipe or RuleDuration for what their
// names say. A selection of rows is refused by RuleRequest.
func (r QueryRequest) Validate() error {
	if err := checkQuery(&r); err != nil {
		return err
	}
	return nil
}

// ValidatePublished is Validate for the request that a client of this SDK sends: its recipes are of its signals, one
// each, which Validate asks only of a request that holds a datasource or the unit of a recipe. A server takes a
// request with neither as a host from before them sends it.
func (r QueryRequest) ValidatePublished() error {
	if err := r.Validate(); err != nil {
		return err
	}
	if err := checkRecipeSignals(&r); err != nil {
		return err
	}
	return nil
}

func checkQuery(r *QueryRequest) *Error {
	if err := checkConnection(r.Connection); err != nil {
		return err
	}
	if err := checkQuerySubjects(r); err != nil {
		return err
	}
	if err := checkQuerySignals(r.Signals); err != nil {
		return err
	}
	if err := checkReadWindow(&r.Window); err != nil {
		return err
	}
	if err := refuseProviderText(RuleRequest, "", "the datasource", r.Datasource, MaxDatasourceIDBytes); err != nil {
		return err
	}
	if err := checkRecipes(r.Recipes); err != nil {
		return err
	}
	if forAnEvaluator(r) {
		if err := checkRecipeSignals(r); err != nil {
			return err
		}
	}
	if r.Deadline <= 0 || r.Deadline > MaxDeadline {
		return refuseFrame(RuleDuration, "the deadline is not above zero or is above its cap")
	}
	return nil
}

func checkQuerySubjects(r *QueryRequest) *Error {
	if len(r.Subjects) == 0 || len(r.Subjects) > MaxSubjects {
		return refuseFrame(RuleRequest, "the request has no subject or more than the cap allows")
	}
	seen := make(map[string]struct{}, len(r.Subjects))
	for i := range r.Subjects {
		identity, err := checkQuerySubject(r.Connection, &r.Subjects[i])
		if err != nil {
			return refuse(err.Rule, TableSubjects, i, err.Detail)
		}
		if _, again := seen[identity]; again {
			return refuse(RuleRequest, TableSubjects, i, "the subject is repeated")
		}
		seen[identity] = struct{}{}
	}
	return nil
}

// checkQuerySubject checks a subject that a query or the opening of a session asks about: it is a valid subject of a
// plugin that is reached through the connection. It returns the identity that tells it from another subject.
func checkQuerySubject(connection string, s *QuerySubject) (string, *Error) {
	entry := SubjectEntry{PluginID: s.PluginID, Subject: s.Subject}
	if err := checkSubjectText(&entry); err != nil {
		return "", err
	}
	if entry.Subject.Route.Connection != connection {
		return "", refuseFrame(RuleSubjectEntry, "the subject is reached through another connection")
	}
	key, err := entryKey(&entry)
	if err != nil {
		return "", err
	}
	entry.AddressKey = key
	return subjectIdentity(&entry), nil
}

func checkQuerySignals(signals []string) *Error {
	if len(signals) == 0 || len(signals) > MaxSignals {
		return refuseFrame(RuleRequest, "the request has no signal or more than the cap allows")
	}
	for i, id := range signals {
		if err := checkSignalID(id); err != nil {
			return err
		}
		for j := range i {
			if signals[j] == id {
				return refuseFrame(RuleRequest, "a signal of the request is repeated")
			}
		}
	}
	return nil
}

func checkReadWindow(w *ReadWindow) *Error {
	set := 0
	for _, present := range [...]bool{w.Current != nil, w.Range != nil, w.Rows != nil} {
		if present {
			set++
		}
	}
	if set != 1 {
		return refuseFrame(RuleWindow, "the window of the request does not hold exactly one read")
	}
	switch {
	case w.Current != nil:
		return checkCurrentRead(w.Current)
	case w.Range != nil:
		return checkRangeRead(w.Range)
	default:
		return checkRowsRead(w.Rows)
	}
}

func checkCurrentRead(c *CurrentRead) *Error {
	if !safeInt(c.At) {
		return refuseFrame(RuleWindow, "the instant of a current read is beyond the range that a window holds")
	}
	if c.MaxSampleAge < 0 || c.MaxSampleAge > MaxInterval {
		return refuseFrame(RuleDuration, "the sample age is negative or above its cap")
	}
	return nil
}

// checkRangeRead checks the bounds as a frame's window is, and that the grid holds no more points than a series does.
func checkRangeRead(w *Window) *Error {
	if err := checkWindowBounds(w); err != nil {
		return err
	}
	if w.Step > 0 && (w.To-w.From)/w.Step >= MaxPoints {
		return refuseFrame(RuleWindow, "the range holds more points on its grid than a series holds")
	}
	return nil
}

func checkRowsRead(r *RowsRead) *Error {
	if !safeInt(r.Since) || !safeInt(r.Until) || r.Since < 0 || r.Until < 0 {
		return refuseFrame(RuleWindow, "the span of a read of rows is beyond the range that a window holds")
	}
	if r.Until != 0 && r.Since > r.Until {
		return refuseFrame(RuleWindow, "the span of a read of rows does not go forward")
	}
	if r.Limit < 1 || r.Limit > MaxRows {
		return refuseFrame(RuleWindow, "the limit of a read of rows is below one or above the cap on rows")
	}
	if r.Order != OrderNewestFirst && r.Order != OrderOldestFirst {
		return refuseFrame(RuleWindow, "the order of a read of rows is not an order")
	}
	if r.Selection != nil {
		if err := checkSelection(r.Selection); err != nil {
			return err
		}
	}
	return refuseText(RuleCursor, "", "the cursor", r.Cursor, MaxCursorBytes)
}

// forAnEvaluator reports whether the request holds a datasource or the unit of a recipe, which only a host from after
// the evaluators sends.
func forAnEvaluator(r *QueryRequest) bool {
	return r.Datasource != "" || slices.ContainsFunc(r.Recipes, func(recipe Recipe) bool { return recipe.Unit != "" })
}

// checkRecipeSignals checks what a query's recipes are of: each defines one of the signals that the query asks for, and
// a datasource is named only to evaluate them.
func checkRecipeSignals(r *QueryRequest) *Error {
	if r.Datasource != "" && len(r.Recipes) == 0 {
		return refuseFrame(RuleRecipe, "the request names a datasource and has no recipe")
	}
	for i := range r.Recipes {
		id := r.Recipes[i].ID
		if !slices.Contains(r.Signals, id) {
			return refuseFrame(RuleRecipe, "a recipe of the request is of no signal that is asked for")
		}
		if slices.ContainsFunc(r.Recipes[:i], func(o Recipe) bool { return o.ID == id }) {
			return refuseFrame(RuleRecipe, "two recipes of the request are of one signal")
		}
	}
	return nil
}

func checkRecipes(recipes []Recipe) *Error {
	if len(recipes) > MaxRecipes {
		return refuseFrame(RuleRecipe, "the request has more recipes than the cap allows")
	}
	size := 0
	for i := range recipes {
		if err := checkRecipe(&recipes[i]); err != nil {
			return err
		}
		size += recipes[i].Size()
	}
	if size > MaxRecipesBytes {
		return refuseFrame(RuleRecipe, "the recipes of the request hold more bytes than the cap allows")
	}
	return nil
}

// QueryResponse is what a provider answers: frames, and the cursor of the next page of a read of rows.
type QueryResponse struct {
	// Frames are the answers. Each is a query frame, with no Seq, that is valid by itself, and together they hold at
	// most MaxResponseBytes. Which pairs they answer for, and the series of each, are what admission checks against the
	// request, because Validate has only the response.
	Frames []Frame
	// NextCursor continues a read of rows in the next request, and is empty when there is no more. It is text of at most
	// MaxCursorBytes.
	NextCursor string
}

// Validate checks the response, and returns the first refusal as an *Error, or nil: a cursor over its cap is
// RuleCursor, frames that hold more bytes than the cap are RuleSize, and a frame that breaks a rule of the frame is
// refused by that rule, with the frame's own *Error.
func (r QueryResponse) Validate() error {
	if err := refuseProviderText(RuleCursor, "", "the cursor", r.NextCursor, MaxCursorBytes); err != nil {
		return err
	}
	if len(r.Frames) > MaxResponseFrames {
		return refuseFrame(RuleSize, "the response has more frames than the cap allows")
	}
	size, structs, encoded := responseCosts(&r)
	if size > MaxResponseBytes {
		return refuseFrame(RuleSize, "the frames of the response hold more bytes than the cap allows")
	}
	// What the response costs a decoder and a conversion, and its bytes on the wire, are what admission counts of the
	// message that ToProto makes: one set of limits, so that the sender refuses what the receiver would.
	if structs > maxWireStructBytes {
		return refuseFrame(RuleSize, "the frames of the response would take more memory than the wire allows")
	}
	if encoded > MaxWireMessageBytes {
		return refuseFrame(RuleSize, "the response is more bytes on the wire than the wire allows")
	}
	for i := range r.Frames {
		if err := r.Frames[i].Validate(nil); err != nil {
			return err
		}
	}
	return nil
}
