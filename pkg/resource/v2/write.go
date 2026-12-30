package resourcev2

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
)

const (
	VerbCreate = "create"

	// RunMark is the key of the label or tag that a create puts on what it makes. Its value is WriteHead.RunID. A run ID
	// has no case: a reader compares it so.
	RunMark = "omniview.dev/run"
	// RunMarkPlain is the key where a slash or a dot is not allowed. Its value is the run ID in lower case: PlainRunMark.
	RunMarkPlain = "omniview-dev-run"

	MaxHandleBytes = 16 << 10
	MaxReportBytes = 192 << 10
)

// CreateFacts is what a person must know before a create. NewController refuses a Create that leaves one unsaid.
type CreateFacts struct {
	Naming Naming `json:"naming"`
	// Overwrites: it can replace an object that exists.
	Overwrites Said `json:"overwrites"`
	// AnswersOnce: the backend tells a value that can never be read again.
	AnswersOnce Said `json:"answersOnce"`
	// Effects are objects that it makes, keeps or removes beside the one that was asked for. NoEffects says none.
	Effects []SideEffect `json:"effects"`
}

type (
	Naming string
	// Said is Yes or No. The empty word is not an answer.
	Said string
)

const (
	NamedByPerson  Naming = "person"
	NamedByBackend Naming = "backend"
	NamedByEither  Naming = "either"

	Yes Said = "yes"
	No  Said = "no"
)

type SideEffect struct {
	ID    string `json:"id"`
	Does  string `json:"does"` // creates, changes, keeps, removes
	Label string `json:"label"`
	Costs Said   `json:"costs"`
}

// NoEffects says that a create touches nothing beside its object.
func NoEffects() []SideEffect { return []SideEffect{} }

// Unsaid is the first fact that is missing or is no word of this version, or empty.
func (f CreateFacts) Unsaid() string {
	said := func(s Said) bool { return s == Yes || s == No }
	switch {
	case !slices.Contains([]Naming{NamedByPerson, NamedByBackend, NamedByEither}, f.Naming):
		return "naming"
	case !said(f.Overwrites):
		return "overwrites"
	case !said(f.AnswersOnce):
		return "answersOnce"
	case f.Effects == nil:
		return "effects"
	}
	for i, e := range f.Effects {
		if !utf8.ValidString(e.ID) || !utf8.ValidString(e.Label) ||
			slices.ContainsFunc(f.Effects[:i], func(o SideEffect) bool { return o.ID == e.ID }) ||
			e.ID == "" ||
			e.Label == "" ||
			!said(e.Costs) ||
			!slices.Contains([]string{"creates", "changes", "keeps", "removes"}, e.Does) {
			return "effects"
		}
	}
	return ""
}

// NewRunID makes the ID of a run: 26 of [A-Z2-7]. It fits a label of Kubernetes, a tag and a request token.
func NewRunID() string { return rand.Text() }

// PlainRunMark is the value of RunMarkPlain.
func PlainRunMark(runID string) string { return strings.ToLower(runID) }

// IsRunMark says that the value of a mark, of either key, names this run. The length keeps out the letters beyond ASCII
// that fold to one of a run ID: each of them is longer.
func IsRunMark(value, runID string) bool {
	return runID != "" && len(value) == len(runID) && strings.EqualFold(value, runID)
}

func validRunID(id string) bool {
	return len(id) == 26 &&
		!strings.ContainsFunc(id, func(r rune) bool { return (r < 'A' || r > 'Z') && (r < '2' || r > '7') })
}

// joined is what a person must know of two creates that serve one type on one connection: the more careful of both.
func (f CreateFacts) joined(g CreateFacts) CreateFacts {
	if f.Naming != g.Naming {
		f.Naming = NamedByEither
	}
	if g.Overwrites == Yes {
		f.Overwrites = Yes
	}
	if g.AnswersOnce == Yes {
		f.AnswersOnce = Yes
	}
	f.Effects = slices.Clone(f.Effects)
	for _, e := range g.Effects {
		if !slices.Contains(f.Effects, e) {
			f.Effects = append(f.Effects, e)
		}
	}
	return f
}

// touches is a side effect that no older host can tell a person: one that costs, or that changes or removes what
// exists.
func (f CreateFacts) touches() bool {
	return slices.ContainsFunc(
		f.Effects,
		func(e SideEffect) bool { return e.Costs == Yes || e.Does == "removes" || e.Does == "changes" },
	)
}

// WriteDeclaration is what a catalog carries of a verb.
type WriteDeclaration struct {
	Verb    string          `json:"verb"`
	Consent json.RawMessage `json:"consent"`
	Hints   json.RawMessage `json:"hints,omitempty"`
}

// DeclaredCreate reads what a catalog says of the create of a type. declared is false where the type says nothing of
// it: a host then uses Mutate, if the type has that capability. After an error the host offers no create. Other verbs
// do not count, and two declarations of this one are an error.
func DeclaredCreate(t ResourceType) (CreateFacts, bool, error) {
	var facts CreateFacts
	var err error
	declared := false
	for _, w := range t.Writes {
		if w.Verb != VerbCreate {
			continue
		}
		if declared {
			return CreateFacts{}, true, NewError(errorCodeUnsupported, "The plugin declares this create twice.")
		}
		declared = true
		if facts, err = ReadCreateFacts(w.Consent); err != nil {
			return CreateFacts{}, true, err
		}
	}
	return facts, declared, nil
}

// WriteHead is what was asked, without the body.
type WriteHead struct {
	Route  AccessRoute      `json:"route"`
	RunID  string           `json:"runId"`
	Verb   string           `json:"verb"`
	Target TypeActionTarget `json:"target"`
	Name   string           `json:"name,omitempty"`
	Place  string           `json:"place,omitempty"`
	// Followed: the host can read the run again. The SDK sets it; it is false for a host from before "writes".
	Followed bool `json:"-"`
}

type WriteRequest struct {
	WriteHead
	Input Value
}

// Format prints the head. An input can hold a secret.
func (r WriteRequest) Format(s fmt.State, _ rune) {
	_, _ = fmt.Fprintf(s, "%+v, input hidden", r.WriteHead)
}

// MarshalJSON refuses. A host saves the head alone.
func (r WriteRequest) MarshalJSON() ([]byte, error) {
	return nil, errors.New("a write request is not for JSON")
}

// RunRef names a run to a plugin that may never have heard of it.
type RunRef struct {
	WriteHead
	Handle Handle // Empty when no answer came.
}

// Handle finds work again. It is a secret, and it does not print itself.
type Handle struct {
	Format uint32
	Data   HandleData
}

// HandleData are the bytes of a handle. No verb of fmt prints them.
type HandleData []byte

func (HandleData) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("hidden")) }

// MarshalJSON refuses.
func (HandleData) MarshalJSON() ([]byte, error) { return nil, errors.New("a handle is not for JSON") }

func (h Handle) String() string               { return "handle" }
func (h Handle) GoString() string             { return "handle" }
func (h Handle) MarshalJSON() ([]byte, error) { return nil, errors.New("a handle is not for JSON") }

type (
	State   string // Of a run that goes on. Another word reads as Running.
	Outcome string // Another word reads as Unknown.
	Effect  string // Another word reads as EffectUnknown.
)

const (
	Running State = "running"

	Succeeded Outcome = "succeeded"
	Failed    Outcome = "failed"
	Refused   Outcome = "refused" // Only of a host, from a refusal. A report cannot say it.
	Unknown   Outcome = "unknown"

	EffectNone    Effect = "none"
	EffectSome    Effect = "some"
	EffectAll     Effect = "all"
	EffectUnknown Effect = "unknown"
)

type RunFacts struct {
	Reference *ResourceReference `json:"reference,omitempty"` // As soon as it is known, also after a failure.
	Record    *Record            `json:"-"`
	// Objects are what else was touched, or what could be ours after CannotTell.
	Objects []RunObject `json:"objects,omitempty"`
	More    uint32      `json:"more,omitempty"`
	// Complete: the plugin looked for all of them by the clock of the backend, the declared effects included.
	Complete bool     `json:"complete,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

type RunObject struct {
	Reference *ResourceReference `json:"reference,omitempty"`
	Label     string             `json:"label"`
	Change    string             `json:"change,omitempty"` // created, updated, deleted, kept
	Effect    string             `json:"effect,omitempty"` // The SideEffect that it settles.
}

type RunStatus struct {
	State   State    `json:"state"`
	Effect  Effect   `json:"effect,omitempty"`
	Waits   []string `json:"waits,omitempty"`
	AgainMS uint32   `json:"againMs,omitempty"`
	RunFacts
}

type RunEnd struct {
	Outcome Outcome `json:"outcome"`
	Effect  Effect  `json:"effect"`
	Usable  bool    `json:"usable,omitempty"`
	Reason  *Reason `json:"reason,omitempty"`
	RunFacts
}

type Reason struct {
	Code    string            `json:"code"`
	Word    string            `json:"word,omitempty"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// RunReport is one of the three.
type RunReport struct {
	Going  *RunStatus
	End    *RunEnd
	Cannot *CannotReport
	Handle Handle
}

type CannotReport struct {
	Seen []RunObject `json:"seen,omitempty"`
	// Final: another look cannot say more, as there is nothing to look for.
	Final bool `json:"final,omitempty"`
}

// Stored is a create that is done.
func Stored(r Record) RunReport {
	return Finished(
		RunEnd{Outcome: Succeeded, Effect: EffectAll, RunFacts: RunFacts{Record: &r, Reference: &r.Reference}},
	)
}

// Going is work that goes on in the backend. h finds it again.
func Going(h Handle, s RunStatus) RunReport { return RunReport{Going: &s, Handle: h} }

// Finished is any other end. A pair of words that makes no sense becomes unknown, and an object that was changed is
// never told beside "nothing was changed".
func Finished(e RunEnd) RunReport {
	e = e.legal()
	return RunReport{End: &e}
}

// legal leaves a success alone: its "none" speaks of the object that was asked for, which was there already.
func (e RunEnd) legal() RunEnd {
	if e.Outcome != Succeeded && e.Effect == EffectNone && slices.ContainsFunc(e.Objects, func(o RunObject) bool {
		return slices.Contains([]string{"created", "updated", "deleted"}, o.Change)
	}) {
		e.Effect = EffectSome
	}
	e.Outcome, e.Effect = LegalEnd(e.Outcome, e.Effect)
	return e
}

// CannotTell is a look that proves nothing. An object that is not there, or that has the same name, is no proof.
func CannotTell(seen ...RunObject) RunReport { return RunReport{Cannot: &CannotReport{Seen: seen}} }

// LegalEnd reads a pair of words, also of a later version. It never makes a success or a "nothing" of what it does not
// know.
func LegalEnd(o Outcome, e Effect) (Outcome, Effect) {
	if !slices.Contains([]Effect{EffectNone, EffectSome, EffectAll}, e) {
		e = EffectUnknown
	}
	switch {
	case o == Succeeded && (e == EffectAll || e == EffectNone), o == Failed:
		return o, e
	case e == EffectNone: // Only a success, a failure or a refusal can say that nothing changed.
		e = EffectUnknown
	}
	return Unknown, e
}

// Refuse is the error of a write that changed nothing and will change nothing, by the plugin or by its backend. Every
// other error of a create says that nobody knows. It serves Mutate as well: it is WriteRefused with a class and a
// sentence. A client that repeats requests by itself must not use it after a second attempt.
func Refuse(code, message string, fields ...map[string]string) error {
	e := &ResourceOperationError{Code: code, Message: message}
	for _, f := range fields {
		e.Fields = f
	}
	return actionoutcome.MarkRefused(e)
}

// Refusal is a refusal as a host reads it.
type Refusal struct {
	Reason
	Asked bool // The handler was reached.
}

// The words of RunAnswer.Paused. Another one reads as PausedNoContact.
const (
	PausedSignIn       = "signIn"       // UNAUTHORIZED
	PausedNotAllowed   = "notAllowed"   // FORBIDDEN, PERMISSION_DENIED
	PausedAnotherPlace = "anotherPlace" // Said by the SDK.
	PausedNotConnected = "notConnected" // Said by the SDK.
	PausedUnreadable   = "unreadable"   // UNSUPPORTED: this version of the plugin cannot read the handle.
	PausedNoContact    = "noContact"    // Any other error.
)

// knownPause reads the word of a pause, also of a later version.
func knownPause(word string) string {
	switch word {
	case PausedSignIn, PausedNotAllowed, PausedAnotherPlace, PausedNotConnected, PausedUnreadable:
		return word
	}
	return PausedNoContact
}

// RunAnswer has exactly one of the three.
type RunAnswer struct {
	Report  *RunReport
	Refused *Refusal
	Paused  string
}

// The Format methods print known words, codes and counts. What a plugin writes freely can repeat the input, so it is
// in no log.

func (r RunReport) Format(s fmt.State, verb rune) {
	switch {
	case r.Going != nil:
		r.Going.Format(s, verb)
	case r.End != nil:
		r.End.Format(s, verb)
	default:
		_, _ = s.Write([]byte("cannot tell"))
	}
}

func (r RunStatus) Format(s fmt.State, _ rune) {
	_, _ = fmt.Fprintf(s, "going %s", knownEffect(r.Effect))
}

func (e RunEnd) Format(s fmt.State, _ rune) {
	outcome, effect := LegalEnd(e.Outcome, e.Effect)
	_, _ = fmt.Fprintf(s, "ended %s %s", outcome, effect)
	if e.Reason != nil {
		_, _ = fmt.Fprintf(s, " %v", *e.Reason)
	}
}

func (f RunFacts) Format(s fmt.State, _ rune) {
	_, _ = fmt.Fprintf(s, "%d objects, %d more, %d warnings", len(f.Objects), f.More, len(f.Warnings))
}

func (RunObject) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("an object")) }

func (c CannotReport) Format(s fmt.State, _ rune) {
	_, _ = fmt.Fprintf(s, "cannot tell, %d seen", len(c.Seen))
}

func (r Reason) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte(ErrorCode(&ResourceOperationError{Code: r.Code})))
}

func knownEffect(e Effect) Effect {
	if slices.Contains([]Effect{EffectNone, EffectSome, EffectAll}, e) {
		return e
	}
	return EffectUnknown
}

// owned is a copy whose facts can be cut.
func (r RunReport) owned() RunReport {
	switch {
	case r.Going != nil:
		r.Going = new(*r.Going)
	case r.End != nil:
		r.End = new(*r.End)
	case r.Cannot != nil:
		r.Cannot = new(*r.Cannot)
	}
	return r
}

func (r *RunReport) withoutRecord() *RunReport {
	out := r.owned()
	out.facts().Record = nil
	return &out
}

func member[T any](m map[string]json.RawMessage, name string, into *T) {
	var v T
	if raw, ok := m[name]; ok && json.Unmarshal(raw, &v) == nil {
		*into = v
	}
}

// texts reads a list of sentences. One of another form costs itself.
func texts(raw json.RawMessage) []string {
	var out []string
	var items []json.RawMessage
	_ = json.Unmarshal(raw, &items)
	for _, item := range items {
		var text string
		if json.Unmarshal(item, &text) == nil {
			out = append(out, text)
		}
	}
	return out
}

func readReason(raw json.RawMessage) *Reason {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	r := &Reason{}
	member(m, "code", &r.Code)
	member(m, "word", &r.Word)
	member(m, "message", &r.Message)
	var fields map[string]json.RawMessage
	member(m, "fields", &fields)
	for path := range fields {
		text := ""
		if member(fields, path, &text); text == "" {
			continue
		}
		if r.Fields == nil {
			r.Fields = map[string]string{}
		}
		r.Fields[path] = text
	}
	return r
}

// moreBy counts up and stays at the largest number.
func moreBy(more uint32, by uint32) uint32 {
	if by > math.MaxUint32-more {
		return math.MaxUint32
	}
	return more + by
}

// objects reads the objects of a report, and counts those that cost themselves.
func objects(raw json.RawMessage) ([]RunObject, uint32) {
	var out []RunObject
	var lost uint32
	var items []json.RawMessage
	if len(raw) == 0 {
		return nil, 0
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil, 1
	}
	for _, item := range items {
		// A reference that cannot be read leaves the label, which is what a person needs.
		var m map[string]json.RawMessage
		var o RunObject
		if json.Unmarshal(item, &m) != nil {
			lost++
			continue
		}
		member(m, "reference", &o.Reference)
		member(m, "label", &o.Label)
		member(m, "change", &o.Change)
		member(m, "effect", &o.Effect)
		if o.Label == "" && o.Reference == nil {
			lost++
			continue
		}
		out = append(out, o)
	}
	return out, lost
}

func (r *RunReport) facts() *RunFacts {
	switch {
	case r.Going != nil:
		return &r.Going.RunFacts
	case r.End != nil:
		return &r.End.RunFacts
	}
	return nil
}

// fit cuts objects, and then warnings, until the report fits. The end, its words and the reason are never cut.
func (r *RunReport) fit() ([]byte, error) {
	for {
		raw, err := r.Encode()
		if err != nil || len(raw) <= MaxReportBytes {
			return raw, err
		}
		f := r.facts()
		switch {
		case f == nil && len(r.Cannot.Seen) > 0:
			r.Cannot.Seen = r.Cannot.Seen[:len(r.Cannot.Seen)/2]
		case f != nil && len(f.Objects) > 0:
			keep := len(f.Objects) / halve
			f.More, f.Complete = moreBy(f.More, uint32(len(f.Objects)-keep)), false //nolint:gosec // Not negative.
			f.Objects = firstObjects(f.Objects, keep)
		case f != nil && len(f.Warnings) > 0:
			f.Warnings = f.Warnings[:len(f.Warnings)/halve]
		default:
			return nil, NewError("RESOURCE_LIMIT", "The facts of a report are too long.")
		}
	}
}

// The bounds of the texts of an answer. What is longer is cut, so that an end can always be sent.
const (
	maxMessage = 4 << 10
	maxText    = 256
	maxTexts   = 32
	maxObjects = 1000 // About what MaxReportBytes can hold. The rest is counted.
	// maxReference bounds a reference in a report. A longer one costs itself.
	maxReference = 4 << 10
	halve        = 2 // What does not fit is cut to half, until it does.
)

func cut(text string, limit int) string {
	if len(text) > limit {
		text = strings.Clone(text[:limit]) // Else the whole text stays in memory.
	}
	return strings.ToValidUTF8(text, "")
}

// firstObjects keeps n objects, those of a declared side effect before others: a person was told of them. It copies, so
// that the long list does not stay in memory.
func firstObjects(objects []RunObject, n int) []RunObject {
	out := make([]RunObject, 0, n)
	for _, declared := range []bool{true, false} {
		for _, o := range objects {
			if (o.Effect != "") == declared && len(out) < n {
				out = append(out, o)
			}
		}
	}
	return out
}

func cutAll(texts []string) []string {
	var out []string
	for _, text := range texts[:min(len(texts), maxTexts)] {
		out = append(out, cut(text, maxText))
	}
	return out
}

func (r Reason) bounded() Reason {
	out := Reason{Code: r.Code, Word: cut(r.Word, maxText), Message: cut(r.Message, maxMessage)}
	if out.Code != "" {
		out.Code = ErrorCode(&ResourceOperationError{Code: out.Code})
	}
	for path, message := range r.Fields {
		if out.Fields == nil {
			out.Fields = map[string]string{}
		}
		if len(out.Fields) < maxTexts {
			out.Fields[cut(path, maxText)] = cut(message, maxText)
		}
	}
	return out
}

// bounded is an answer that fits the wire, whatever the handler said.
func (r RunReport) bounded() RunReport {
	var facts *RunFacts
	switch {
	case r.Going != nil:
		s := *r.Going
		s.State, s.Effect, s.Waits = State(cut(string(s.State), maxText)), knownEffect(s.Effect), cutAll(s.Waits)
		r.Going, facts = &s, &s.RunFacts
	case r.End != nil:
		e := r.End.legal()
		if e.Reason != nil {
			e.Reason = new(e.Reason.bounded())
		}
		r.End, facts = &e, &e.RunFacts
	default:
		if r.Cannot != nil { // The handler can keep what it gave.
			r.Cannot = new(*r.Cannot)
			r.Cannot.Seen = slices.Clone(r.Cannot.Seen[:min(len(r.Cannot.Seen), maxObjects)])
		}
		if len(r.Handle.Data) > MaxHandleBytes {
			r.Handle = Handle{}
		}
		return r
	}
	if lost := len(facts.Objects) - maxObjects; lost > 0 {
		facts.More, facts.Complete = moreBy(facts.More, uint32(lost)), false //nolint:gosec // Positive here.
		facts.Objects = firstObjects(facts.Objects, maxObjects)
	}
	facts.Warnings = cutAll(facts.Warnings)
	if len(r.Handle.Data) > MaxHandleBytes {
		r.Handle = Handle{}
		said := []string{"The plugin gave a handle that is too long. It was left out."} // First, so that no cut takes it.
		facts.Warnings = append(said, facts.Warnings[:min(len(facts.Warnings), maxTexts-1)]...)
	}
	return r
}

// Joined lays a later look over an end that is known. It fills in what was not known and takes nothing back: an outcome
// other than unknown stays, and an effect only rises. A host uses it for the end that it has saved, since a plugin that
// was started again has forgotten the first one.
func (e RunEnd) Joined(later RunEnd) RunEnd {
	if e.Outcome == Unknown && later.Outcome != Unknown {
		e.learnOutcome(later)
	}
	rank := func(f Effect) int { return slices.Index([]Effect{EffectNone, EffectSome, EffectAll}, f) } // -1: unknown.
	if rank(later.Effect) > rank(e.Effect) && (e.Outcome != Succeeded || later.Effect == EffectAll) {
		e.Effect = later.Effect // A success has no "some": it would make the end unknown.
	}
	if e.Reference == nil || later.Reference != nil && sameObject(e.Reference, later.Reference) {
		e.Reference = later.Reference // The later one has the authority of today.
	}
	if later.Record != nil && (e.Reference == nil || sameObject(e.Reference, &later.Record.Reference)) {
		e.Record = later.Record
	}
	e.Objects = joinObjects(e.Objects, later.Objects)
	e.Warnings = addWarnings(e.Warnings, later.Warnings)
	if later.Complete {
		e.More, e.Complete = later.More, true
	} else {
		e.More = max(e.More, later.More)
	}
	e = e.legal() // It reads the objects, so it comes before the cut.
	// The next look brings the same ones again, so they are not added up.
	if lost := len(e.Objects) - maxObjects; lost > 0 {
		e.More, e.Complete = max(e.More, uint32(lost)), false //nolint:gosec // Positive here.
		e.Objects = firstObjects(e.Objects, maxObjects)
	}
	return e
}

// learnOutcome takes over the outcome of a later look, for an end whose outcome was not known.
func (e *RunEnd) learnOutcome(later RunEnd) {
	e.Outcome, e.Usable, e.Reason = later.Outcome, later.Usable, later.Reason
	switch { // A success has no "some" and no "unknown": either would make the end unknown again.
	case e.Outcome != Succeeded || e.Effect == EffectAll:
	case e.Effect == EffectSome:
		e.Effect = EffectAll
	default:
		e.Effect = later.Effect
	}
	if later.Reference != nil && e.Reference != nil && !sameObject(e.Reference, later.Reference) {
		// The end that was found has an object of its own. What was thought before stays as one that was touched.
		before := RunObject{Reference: e.Reference, Label: cut(e.Reference.Address.ID, maxText)}
		e.Objects = append(slices.Clip(e.Objects), before)
		e.Reference, e.Record = nil, nil
	}
}

func addWarnings(known, later []string) []string {
	for _, warning := range later {
		if !slices.Contains(known, warning) && len(known) < maxTexts {
			known = append(slices.Clip(known), warning)
		}
	}
	return known
}

// sameObject compares without the authority, which the host makes anew at each start. That both looks reached the same
// account was checked before each of them.
func sameObject(a, b *ResourceReference) bool {
	x, y := a.Address, b.Address
	x.Authority = y.Authority
	return sameAddress(x, y)
}

// joinObjects adds what a later look saw. An object is the same by its address, or, where one side has none, by its
// effect and its label, or as the only one of its effect. Each known object takes at most one later one.
func joinObjects(known, later []RunObject) []RunObject {
	out, taken, joined := slices.Clone(known), make([]bool, len(known)), make([]bool, len(later))
	for _, same := range sameness(known, later) {
		for j, o := range later {
			for i := range known {
				if joined[j] || taken[i] || !same(known[i], o) {
					continue
				}
				taken[i], joined[j] = true, true
				out[i].take(o)
			}
		}
	}
	for j, o := range later {
		if !joined[j] {
			out = append(out, o)
		}
	}
	return out
}

// sameness is the ways in which a known and a later object are one, the surest first.
func sameness(known, later []RunObject) []func(k, o RunObject) bool {
	perEffect := func(list []RunObject) map[string]int {
		n := map[string]int{}
		for _, o := range list {
			n[o.Effect]++
		}
		return n
	}
	knownOf, laterOf := perEffect(known), perEffect(later)
	return []func(k, o RunObject) bool{
		func(k, o RunObject) bool {
			return k.Reference != nil && o.Reference != nil && sameObject(k.Reference, o.Reference)
		},
		func(k, o RunObject) bool {
			return (k.Reference == nil || o.Reference == nil) && k.Effect == o.Effect && k.Label == o.Label
		},
		func(k, o RunObject) bool {
			return k.Reference == nil && o.Reference != nil && o.Effect != "" && k.Effect == o.Effect &&
				knownOf[o.Effect] == 1 && laterOf[o.Effect] == 1
		},
	}
}

// take lays what a later look saw of this object over it.
func (k *RunObject) take(o RunObject) {
	if o.Reference != nil {
		k.Reference, k.Label = o.Reference, o.Label
	}
	if o.Change != "" && (o.Change != "kept" || k.Change == "") { // "Kept" takes no change back that was seen.
		k.Change = o.Change
	}
	if k.Effect == "" {
		k.Effect = o.Effect
	}
}

func (r *Reason) codeOr(other string) string {
	if r == nil || r.Code == "" {
		return other
	}
	return r.Code
}

func (r *Reason) messageOr(other string) string {
	if r == nil || r.Message == "" {
		return other
	}
	return r.Message
}

func (r *Reason) fields() map[string]string {
	if r == nil {
		return nil
	}
	return r.Fields
}
