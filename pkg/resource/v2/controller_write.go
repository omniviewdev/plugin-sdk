package resourcev2

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	"github.com/omniviewdev/plugin-sdk/internal/withoutplace"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const (
	lookLimit     = 30 * time.Second // Of one ObserveRun.
	placeLimit    = 5 * time.Second  // Of Lifecycle.Reached.
	memoryLimit   = 1024             // Begins that this process remembers.
	memoryAge     = time.Hour
	memoryRecords = 64 << 20 // Bytes of the records in them. Beyond it the oldest record goes, and its end stays.
)

const (
	coverageComplete = "complete"
	codeNotStarted   = "CONNECTION_NOT_STARTED"
)

// beginLimit is the time of a handler, which does not end with the call that brought it. Tests shorten it.
//
//nolint:gochecknoglobals // See above.
var beginLimit = 10 * time.Minute

// runMemory is what one process knows of the writes that it began. The zero value is ready.
type runMemory struct {
	mu      sync.Mutex
	begun   map[string]*begunRun
	records []*begunRun // Those whose answer still has its record, oldest first.
	held    int         // Bytes of these records.
}

type begunRun struct {
	done   chan struct{} // Closed when the handler has answered.
	asked  [sha256.Size]byte
	began  time.Time
	ended  time.Time
	answer RunAnswer // Never written to: readers hold it without the lock.
	size   int       // Of its record.
	err    error
	settle bool // The end leaves something open that a look can still find.
	gone   bool // It is in begun no more. A look that was out can still come back.
}

// start answers the run of this ID, and whether this call made it.
func (m *runMemory) start(id string, asked [sha256.Size]byte) (*begunRun, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.begun[id]; r != nil {
		return r, false
	}
	if m.begun == nil {
		m.begun = map[string]*begunRun{}
	}
	if len(m.begun) >= memoryLimit {
		for old, b := range m.begun {
			if !b.ended.IsZero() && time.Since(b.ended) > memoryAge {
				delete(m.begun, old)
				m.held -= b.size
				b.size, b.gone = 0, true
			}
		}
		m.records = slices.DeleteFunc(m.records, func(b *begunRun) bool { return b.size == 0 })
	}
	r := &begunRun{done: make(chan struct{}), asked: asked, began: time.Now()}
	m.begun[id] = r
	return r, true
}

func (m *runMemory) get(id string) *begunRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.begun[id]
}

func (m *runMemory) finish(r *begunRun, a RunAnswer, settle bool, err error) {
	size := recordSize(a.Report)
	m.mu.Lock()
	defer m.mu.Unlock()
	r.answer, r.settle, r.err, r.ended = a, settle, err, time.Now()
	m.hold(r, size)
	close(r.done)
}

// settled lays a later look over what is known now, which another look may have changed meanwhile.
func (m *runMemory) settled(r *begunRun, later RunEnd) RunAnswer {
	size := recordSize(&RunReport{End: &later})
	m.mu.Lock()
	defer m.mu.Unlock()
	known := r.answer.Report
	e := known.End.Joined(later)
	r.answer = RunAnswer{Report: &RunReport{End: &e, Handle: known.Handle}}
	r.settle = e.Outcome == Unknown || e.Effect == EffectUnknown || !e.Complete
	answer := r.answer
	switch e.Record {
	case known.End.Record:
	case nil:
		m.hold(r, 0)
	default:
		m.hold(r, size)
	}
	return answer
}

// hold counts the record that an answer has now, and lets the oldest ones go when they are too many. The newest stays,
// also when it is too large alone. The caller holds mu.
func (m *runMemory) hold(r *begunRun, size int) {
	if r.size > 0 {
		m.held -= r.size
		r.size = 0
		m.records = slices.DeleteFunc(m.records, func(b *begunRun) bool { return b == r })
	}
	if size == 0 || r.gone {
		return
	}
	r.size = size
	m.held += size
	m.records = append(m.records, r)
	for m.held > memoryRecords && len(m.records) > 1 {
		old := m.records[0]
		m.records[0] = nil
		m.records = m.records[1:]
		m.held -= old.size
		old.size = 0
		old.answer.Report = old.answer.Report.withoutRecord()
	}
}

// recordSize is what a record weighs, and 0 without one. One that cannot be sent weighs all there is, so it goes first.
func recordSize(r *RunReport) int {
	if r == nil || r.facts() == nil || r.facts().Record == nil {
		return 0
	}
	p, err := ToProtoRecord(*r.facts().Record)
	if err != nil {
		return memoryRecords
	}
	return max(1, proto.Size(p))
}

// digest tells whether a run ID came again with another request. The request itself can hold a secret and is not kept.
func (r WriteRequest) digest() [sha256.Size]byte {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode(r.WriteHead)
	if input, err := ToProtoValue(r.Input); err == nil { // Another one did not come over the wire.
		raw, _ := proto.MarshalOptions{Deterministic: true}.Marshal(input)
		h.Write(raw)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// Began reports whether this process has begun the run. What refuses a call for it proves nothing about the run.
func (c *Controller[T]) Began(runID string) bool { return c.runs.get(runID) != nil }

// snapshot is what is known of a run that has answered.
func (m *runMemory) snapshot(r *begunRun) (RunAnswer, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return r.answer, r.settle, r.err
}

// Write runs one write. A second one with the same run ID gets the first answer. The handler goes on when the call that
// brought it ends, and its answer is kept for ObserveRun.
func (c *Controller[T]) Write(ctx context.Context, in WriteRequest) (RunAnswer, error) {
	if !validRunID(in.RunID) {
		return RunAnswer{}, actionoutcome.MarkRefused(invalid("invalid run id"))
	}
	if err := ctx.Err(); err != nil && !c.Began(in.RunID) { // It came too late to begin.
		return RunAnswer{}, actionoutcome.MarkRefused(err)
	}
	asked := in.digest()
	run, first := c.runs.start(in.RunID, asked)
	if run.asked != asked {
		return RunAnswer{}, actionoutcome.MarkUnknown(NewError("CONFLICT", "This run ID belongs to another write."))
	}
	var own RunAnswer // The caller that began it gets its record, also when the memory has let it go already.
	if first {
		go func() {
			begin, cancel := context.WithTimeout(context.WithoutCancel(ctx), beginLimit)
			defer cancel()
			in.Followed = true
			answer, settle, err := c.write(begin, in)
			own = answer
			c.runs.finish(run, answer, settle, err)
		}()
	}
	select {
	case <-run.done:
		a, _, err := c.runs.snapshot(run)
		if first {
			a = own
		}
		return a, err
	case <-ctx.Done():
		return RunAnswer{}, actionoutcome.MarkUnknown(ctx.Err())
	}
}

// write answers the answer, and whether a later look can still find something.
func (c *Controller[T]) write(ctx context.Context, in WriteRequest) (RunAnswer, bool, error) {
	report, effects, asked, err := c.create(ctx, in)
	switch {
	case err == nil:
		settle := false
		if e := report.End; e != nil {
			settle = e.Outcome == Unknown || e.Effect == EffectUnknown || effects && !e.Complete
		}
		return RunAnswer{Report: &report}, settle, nil
	case actionoutcome.IsRefused(err):
		return RunAnswer{Refused: &Refusal{Reason: reasonOf(err), Asked: asked}}, false, nil
	}
	return RunAnswer{}, false, actionoutcome.MarkUnknown(err)
}

func reasonOf(err error) Reason {
	r := Reason{Code: ErrorCode(err)}
	var said *ResourceOperationError
	if errors.As(err, &said) {
		r.Message, r.Fields = said.Message, said.Fields
	}
	return r.bounded()
}

// create answers the report, whether the create declares side effects, and whether the handler was asked.
//
//nolint:nonamedreturns // The deferred guardWrite and refusedUnasked read and set them.
func (c *Controller[T]) create(
	ctx context.Context,
	in WriteRequest,
) (report RunReport, effects, asked bool, err error) {
	var r *Registration[T]
	defer c.guardWrite(ctx, "write", &r, &err)
	defer refusedUnasked(&asked, &err)
	ctx, client, done, err := c.lease(ctx, in.Route)
	if err != nil {
		return report, false, asked, err
	}
	defer done()
	var descriptor ResourceType
	r, descriptor, err = c.resolveTarget(ctx, operationTarget{
		route: in.Route, provider: in.Target.Provider, typ: in.Target.Type, scope: in.Target.Scope,
		operation: mutationOperation(in.Verb),
	})
	switch {
	case err != nil:
		return report, false, asked, err
	case in.Verb != VerbCreate || r.Create == nil:
		return report, false, asked, NewError(errorCodeUnsupported, "This plugin cannot do that.")
	case r.CreateFacts.Naming == NamedByBackend && in.Name != "":
		return report, false, asked, invalid("The backend names this object.")
	case r.CreateFacts.Naming == NamedByPerson && in.Name == "":
		return report, false, asked, invalid("The object needs a name.")
	case !told(descriptor, r.CreateFacts):
		return report, false, asked, NewError(
			"RESET_REQUIRED",
			"What this create does has changed since it was confirmed. Nothing was sent.",
		)
	}
	// The last check: the catalog and the registration are code of the plugin, and the account can move while they run.
	if err = c.samePlace(ctx, in.Route, client, in.Place); err != nil {
		return report, false, asked, err
	}
	asked = true
	report, err = r.Create(ctx, client, in)
	if err == nil && report.facts() == nil && report.Cannot == nil {
		err = NewError(errorCodeInternal, "The create answered nothing.")
	}
	if err != nil {
		return report, false, asked, err
	}
	report = report.bounded()
	bindReport(&report, in.WriteHead, descriptor)
	return report, len(r.CreateFacts.Effects) > 0, asked, nil
}

// told reports whether the catalog says all that a create does.
func told(descriptor ResourceType, facts CreateFacts) bool {
	shown, declared, err := DeclaredCreate(descriptor)
	return declared && err == nil && reflect.DeepEqual(shown, shown.joined(facts))
}

// samePlace refuses where the client reaches another account than the question named, or where nobody can say.
func (c *Controller[T]) samePlace(ctx context.Context, route AccessRoute, client *T, shown string) error {
	if c.cfg.Lifecycle == nil || c.cfg.Lifecycle.Reached == nil {
		if shown != "" {
			return NewError("RESET_REQUIRED", "The account cannot be checked any more. Nothing was sent.")
		}
		return nil
	}
	reached, err := c.reached(ctx, route, client)
	switch {
	case err != nil:
		return NewError("UNAVAILABLE", "Could not check which account this is. Nothing was sent.")
	case shown == "":
		return NewError("RESET_REQUIRED", "The account was not known when this was confirmed. Nothing was sent.")
	case reached != shown:
		return NewError("RESET_REQUIRED", "The connection reaches another account. Nothing was sent.")
	}
	return nil
}

// reached asks which account the client reaches. The caller holds a lease of the route's client. A hook that does not
// hear its context holds up no caller, but it keeps the client: that is destroyed when the hook has returned.
func (c *Controller[T]) reached(ctx context.Context, route AccessRoute, client *T) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, placeLimit)
	defer cancel()
	c.mu.Lock()
	users := &c.clients[route.Connection].users
	users.Add(1)
	c.mu.Unlock()
	type answer struct {
		place string
		err   error
	}
	said := make(chan answer, 1)
	go func() {
		defer users.Done()
		a := answer{err: NewError(errorCodeInternal, "Reached panicked.")}
		defer func() {
			if recovered := recover(); recovered != nil {
				guardPanic(ctx, "reached", recovered)
			}
			said <- a
		}()
		place, err := c.cfg.Lifecycle.Reached(ctx, client)
		a = answer{place, err}
	}()
	select {
	case a := <-said:
		if a.err == nil && !types.ValidPlace(a.place) {
			a.err = NewError(
				errorCodeInternal,
				"Reached must answer 1 to 128 visible ASCII characters, and no URL or login.",
			)
		}
		return a.place, a.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// placed adds to a status which account its client reaches.
func (c *Controller[T]) placed(ctx context.Context, status types.ConnectionStatus) types.ConnectionStatus {
	if withoutplace.Marked(ctx) || !c.cfg.reaches() {
		return status
	}
	status.PlaceState = types.PlaceNotKnown // Empty means that there is no hook.
	if status.Status != types.ConnectionStatusConnected || status.Connection == nil {
		return status
	}
	leased, client, done, err := c.lease(ctx, AccessRoute{Connection: status.Connection.ID})
	if err != nil {
		return status
	}
	defer done()
	c.mu.Lock()
	same := status.ClientID == "" || c.clients[status.Connection.ID].id == status.ClientID
	c.mu.Unlock()
	if !same { // A later client can reach another account.
		return status
	}
	if place, bad := c.reached(leased, AccessRoute{Connection: status.Connection.ID}, client); bad == nil {
		status.Place, status.PlaceState = place, types.PlaceReached
	}
	return status
}

// bindReport fills in the identity that only the host issues, and drops a reference or a record that breaks its rules:
// the end stays.
func bindReport(report *RunReport, head WriteHead, descriptor ResourceType) {
	facts := report.facts()
	if facts == nil {
		facts = &RunFacts{Objects: report.Cannot.Seen}
	}
	if facts.Reference != nil {
		facts.Reference = bindReference(*facts.Reference, head, descriptor)
	}
	facts.Objects = slices.Clone(facts.Objects)
	for i := range facts.Objects {
		o := &facts.Objects[i]
		o.Label, o.Change, o.Effect = cut(o.Label, maxText), cut(o.Change, maxText), cut(o.Effect, maxText)
		if o.Reference != nil {
			if o.Label == "" {
				o.Label = cut(o.Reference.Address.ID, maxText)
			}
			o.Reference = bindReference(*o.Reference, head, descriptor)
		}
	}
	if report.Cannot != nil {
		report.Cannot.Seen = facts.Objects
	}
	if facts.Record != nil {
		facts.Record = bindRecord(*facts.Record, head, descriptor)
	}
}

// bindReference is nil for a reference that breaks its rules.
func bindReference(ref ResourceReference, head WriteHead, descriptor ResourceType) *ResourceReference {
	a := &ref.Address
	if a.Provider == "" {
		a.Provider, a.Authority = head.Target.Provider, head.Target.Authority
	}
	if a.Type == "" {
		a.Type = head.Target.Type
	}
	if len(a.Scope) == 0 && a.Type == head.Target.Type {
		a.Scope = identityOf(head.Target.Scope, descriptor.IdentityDimensions)
	}
	if raw, err := json.Marshal(ref); err != nil || len(raw) > maxReference || ValidateAddress(*a) != nil {
		return nil
	}
	return &ref
}

// bindRecord is nil for a record that breaks its rules.
func bindRecord(record Record, head WriteHead, descriptor ResourceType) *Record {
	bound := bindReference(record.Reference, head, descriptor)
	if bound == nil {
		return nil
	}
	record.Reference = *bound
	if record.Representation.ID == "" && len(descriptor.Representations) > 0 {
		record.Representation = descriptor.Representations[0]
		for _, p := range descriptor.Representations {
			if p.ID == descriptor.DefaultRepresentation {
				record.Representation = p
			}
		}
	}
	if record.Coverage.Kind == "" {
		record.Coverage = Coverage{Kind: coverageComplete}
	}
	if checkRecord(record, descriptor, head.Target.Provider, head.Target.Authority, "", nil, nil) != nil {
		return nil
	}
	return &record
}

// identityOf is the part of a scope that names one place.
func identityOf(scope QueryScope, dimensions []Dimension) []ScopeEntry {
	var out []ScopeEntry
	for _, d := range dimensions {
		if c := scopeConstraint(scope, d.Name); c != nil && c.Values != nil && len(*c.Values) == 1 {
			out = append(out, ScopeEntry{Dimension: d.Name, Value: (*c.Values)[0]})
		}
	}
	return out
}

// ObserveRun answers what this process still knows of a run, and else what the handler reads.
func (c *Controller[T]) ObserveRun(ctx context.Context, ref RunRef) RunAnswer {
	if run := c.runs.get(ref.RunID); run != nil {
		select {
		case <-run.done:
			if a, known := c.remembered(ctx, run, &ref); known {
				return a
			}
		default:
			// The begin still works: that is never "cannot tell". A handler that does not hear its limit is asked about
			// like one whose process is gone.
			if time.Since(run.began) < beginLimit {
				return RunAnswer{Report: new(Going(Handle{}, RunStatus{State: Running}))}
			}
		}
	}
	return c.observe(ctx, ref)
}

// remembered answers the end or the refusal of a run that has answered. Else a look follows, with the handle that is
// known.
func (c *Controller[T]) remembered(ctx context.Context, run *begunRun, ref *RunRef) (RunAnswer, bool) {
	a, settle, failed := c.runs.snapshot(run)
	if failed != nil {
		return RunAnswer{}, false
	}
	if a.Refused == nil && a.Report.End == nil {
		if len(ref.Handle.Data) == 0 {
			ref.Handle = a.Report.Handle
		}
		return RunAnswer{}, false
	}
	if settle {
		// Another look can find what the end left open. It never takes the end back.
		if later := c.observe(ctx, *ref); later.Report != nil && later.Report.End != nil {
			return c.runs.settled(run, *later.Report.End), true
		}
	}
	return a, true
}

// observe asks the handler.
//
//nolint:nonamedreturns // The deferred function turns an error into a pause.
func (c *Controller[T]) observe(ctx context.Context, ref RunRef) (answer RunAnswer) {
	var r *Registration[T]
	var err error
	ctx, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	defer func() {
		if err != nil {
			answer = RunAnswer{Paused: pausedBy(err)}
		}
	}()
	defer c.guardContext(ctx, "observe_run", &r, &err)
	ctx, client, done, err := c.lease(ctx, ref.Route)
	if err != nil {
		err = nil
		return RunAnswer{Paused: PausedNotConnected}
	}
	defer done()
	registrations, err := c.registrations(ctx, ref.Route, ref.Target.Type)
	if err != nil {
		return answer
	}
	// After the registrations, as for a create: they are code of the plugin, and the account can move while they run.
	other, err := c.elsewhere(ctx, ref.Route, client, ref.Place)
	if err != nil {
		return answer
	}
	if other != nil {
		return *other
	}
	r, withheld := observerOf(registrations, ref.Target.Scope)
	if r == nil {
		if withheld || len(ref.Handle.Data) > 0 { // Another version could read it, and a later one can again.
			return RunAnswer{Paused: PausedUnreadable}
		}
		return RunAnswer{Report: &RunReport{Cannot: &CannotReport{Final: true}}}
	}
	report, err := r.ObserveRun(ctx, client, ref)
	if err != nil {
		return answer
	}
	if report.facts() == nil && report.Cannot == nil {
		err = NewError(errorCodeInternal, "The observation answered nothing.")
		return answer
	}
	report = report.bounded()
	descriptor := ResourceType{Type: ref.Target.Type}
	if facts := report.facts(); facts != nil && facts.Record != nil {
		descriptor = c.recordType(ctx, ref, facts)
	}
	bindReport(&report, ref.WriteHead, descriptor)
	return RunAnswer{Report: &report}
}

// elsewhere answers a look that this client cannot make, because it may not reach the account of the begin.
func (c *Controller[T]) elsewhere(ctx context.Context, route AccessRoute, client *T, place string) (*RunAnswer, error) {
	switch hook := c.cfg.reaches(); {
	case place == "" && hook: // Nobody knew the account of the begin: what is found in this one proves nothing.
		return &RunAnswer{Report: &RunReport{Cannot: &CannotReport{Final: true}}}, nil
	case place != "" && !hook:
		return &RunAnswer{Paused: PausedUnreadable}, nil
	case hook:
		reached, err := c.reached(ctx, route, client)
		if err != nil {
			return nil, err
		}
		if reached != place {
			return &RunAnswer{Paused: PausedAnotherPlace}, nil
		}
	}
	return nil, nil //nolint:nilnil // No answer and no error: the look goes on.
}

// observerOf picks who reads a run of this scope, or nil, and says whether any create of the type is withheld.
func observerOf[T any](registrations []Registration[T], scope QueryScope) (*Registration[T], bool) {
	var r *Registration[T]
	withheld := false
	for i := range registrations {
		withheld = withheld || registrations[i].withheld
		if registrations[i].ObserveRun == nil || !scopeContains(registrations[i].Scope, scope) {
			continue
		}
		if r == nil || r.Create == nil { // Where scopes overlap, the one with the create began the run.
			r = &registrations[i]
		}
	}
	return r, withheld
}

// recordType is what the catalog says of the type, to bind a record by. Without a catalog the record is dropped.
func (c *Controller[T]) recordType(ctx context.Context, ref RunRef, facts *RunFacts) ResourceType {
	descriptor := ResourceType{Type: ref.Target.Type}
	catalog, err := c.Catalog(ctx, CatalogRequest{Route: ref.Route})
	if err != nil {
		facts.Record = nil
	}
	for i := range catalog.Types {
		if catalog.Types[i].Type == ref.Target.Type {
			descriptor = catalog.Types[i]
		}
	}
	return descriptor
}

func pausedBy(err error) string {
	switch ErrorCode(err) {
	case "UNAUTHORIZED":
		return PausedSignIn
	case "FORBIDDEN", "PERMISSION_DENIED":
		return PausedNotAllowed
	case errorCodeUnsupported:
		return PausedUnreadable
	case codeNotStarted:
		return PausedNotConnected
	}
	return PausedNoContact
}

// declareWrites tells what the creates of a type do on this connection.
func declareWrites[T any](typ *ResourceType, registrations []Registration[T]) error {
	typ.Writes = nil
	var facts *CreateFacts
	for _, r := range registrations {
		switch {
		case r.Create == nil || r.withheld:
		case facts == nil:
			facts = new(r.CreateFacts)
		default:
			facts = new(facts.joined(r.CreateFacts))
		}
	}
	if facts == nil {
		return nil
	}
	// Their order says nothing, and must not move the revision of the catalog.
	facts.Effects = slices.Clone(facts.Effects)
	slices.SortFunc(facts.Effects, func(a, b SideEffect) int { return strings.Compare(a.ID, b.ID) })
	consent, err := json.Marshal(facts)
	typ.Writes = []WriteDeclaration{{Verb: VerbCreate, Consent: consent}}
	return err
}

// validateWrites holds a registration, static or resolved, to what a create must say.
func validateWrites[T any](r Registration[T], reached bool) error {
	if missing := r.CreateFacts.Unsaid(); r.Create != nil && missing != "" {
		return invalid("The create of " + r.Type + " does not say: " + missing + ".")
	}
	if r.ObserveRun != nil && !reached {
		return invalid(
			"ObserveRun of " + r.Type + " needs Lifecycle.Reached: else the run of another account is told as this one. " +
				"A backend without accounts answers an ID that the server gives of itself, else host and port.",
		)
	}
	return nil
}

// withhold takes the create of a type on a connection, by every registration of it, when a resolved one breaks the
// rules of a write. A look stays, so that open runs go on, unless nothing names the account. The rest of the type
// stays, and so does the rest of the catalog.
func withhold[T any](ctx context.Context, registrations []Registration[T], reached bool, err error) {
	logging.Default().Errorw(ctx, "the create of a type is withheld", "type", registrations[0].Type,
		"reason", reasonOf(err).Message)
	for i := range registrations {
		registrations[i].withheld = true
		if !reached {
			registrations[i].ObserveRun = nil
		}
	}
}

// effectsMeet refuses one ID of a side effect that means two things on one connection.
func effectsMeet[T any](a, b Registration[T]) error {
	if a.Type != b.Type || a.Create == nil || b.Create == nil ||
		a.Connection != "" && b.Connection != "" && a.Connection != b.Connection {
		return nil
	}
	for _, e := range a.CreateFacts.Effects {
		for _, o := range b.CreateFacts.Effects {
			if e.ID == o.ID && e != o {
				return invalid("The side effect " + e.ID + " of " + a.Type + " has two meanings.")
			}
		}
	}
	return nil
}

func (c *Config[T]) reaches() bool { return c.Lifecycle != nil && c.Lifecycle.Reached != nil }

// createByMutate serves a host from before "writes".
func (c *Controller[T]) createByMutate(
	ctx context.Context,
	r *Registration[T],
	client *T,
	descriptor ResourceType,
	in MutationRequest,
) (Record, error) {
	a := in.Reference.Address
	if f := r.CreateFacts; f.Naming == NamedByBackend || f.AnswersOnce == Yes || f.Overwrites == Yes || f.touches() {
		return Record{}, Refuse(errorCodeUnsupported, "This needs a newer Omniview.")
	}
	scope, err := ScopeForAddress(a, descriptor)
	if err != nil {
		return Record{}, actionoutcome.MarkRefused(err)
	}
	head := WriteHead{
		Route: in.Route, RunID: NewRunID(), Verb: VerbCreate, Name: a.ID,
		Target: TypeActionTarget{Provider: a.Provider, Authority: a.Authority, Type: a.Type, Scope: scope},
	}
	report, err := r.Create(ctx, client, WriteRequest{WriteHead: head, Input: in.Input})
	if err != nil {
		return Record{}, err
	}
	report = report.bounded()
	if report.facts() != nil {
		bindReport(&report, head, descriptor)
	}
	switch e := report.End; {
	case e == nil && report.Going != nil:
		return Record{}, actionoutcome.MarkUnknown(
			NewError("PARTIAL_RESULT", "The write goes on, and this Omniview cannot follow it."),
		)
	case e == nil:
		return Record{}, actionoutcome.MarkUnknown(NewError("PARTIAL_RESULT", "It is not known if it was created."))
	case e.Outcome == Failed && e.Effect == EffectNone:
		return Record{}, Refuse(
			e.Reason.codeOr("PROVIDER_ERROR"),
			e.Reason.messageOr("Nothing was created."),
			e.Reason.fields(),
		)
	case e.Outcome != Succeeded || e.Record == nil:
		return Record{}, actionoutcome.MarkUnknown(
			NewError("PARTIAL_RESULT", e.Reason.messageOr("Not known what was created.")),
		)
	}
	return *report.End.Record, nil
}
