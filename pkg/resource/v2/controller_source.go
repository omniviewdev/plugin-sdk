package resourcev2

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// sourceCatalogCheckTimeout bounds one check of a changed catalog. A provider must
// honor cancellation: the deadline does not preempt in-process code.
const sourceCatalogCheckTimeout = 5 * time.Second

// OpenSource dispatches a source session under a route lease and catalog fence.
func (c *Controller[T]) OpenSource(ctx context.Context, request SourceOpenRequest, emitter SourceEmitter) (err error) {
	var registration *Registration[T]
	var pages, snapshotItems int
	// The connection id is user data and never goes on the span. A custom
	// resource's type names a third party's API group, so it goes only as a class.
	kindClass := obs.KindClass(request.Target.Type)
	attrs := []attribute.KeyValue{
		attribute.String("source_id", request.SessionID),
		attribute.String(obs.KeyKindClass, kindClass),
		attribute.String("mode", request.Mode),
	}
	if kindClass != "crd" {
		attrs = append(attrs, attribute.String("resource_type", request.Target.Type))
	}
	ctx, span := obs.Tracer().Start(ctx, "sdk.source.open", trace.WithAttributes(attrs...))
	var openEnded sync.Once
	// endOpen closes the handshake span exactly once. A following source ends it
	// when the provider callback starts, so the span never spans the stream lifetime.
	endOpen := func(openErr error) {
		openEnded.Do(func() {
			span.SetAttributes(attribute.Int("snapshot_items", snapshotItems), attribute.Int("pages", pages))
			obs.End(span, openErr, ErrorCode(openErr))
		})
	}
	defer func() { endOpen(err) }()
	defer c.guardContext(ctx, "open_source", &registration, &err)
	if err = ValidateSourceOpenRequest(request); err != nil {
		return err
	}
	if emitter == nil {
		return NewError("INVALID_REQUEST", "Source emitter is required.")
	}
	streamCtx := ctx
	ctx, client, done, err := c.lease(ctx, request.Target.Route)
	if err != nil {
		return err
	}
	defer done()
	// Read before the catalog is: a change told while the source is admitted is checked for at its first emission.
	catalogChanges := c.catalogChanges.Load()
	operation := sourceOperation(request)
	target := request.Target
	var address *ResourceAddress
	if operation == OperationGet {
		address = request.Point
	}
	registration, descriptor, err := c.resolve(
		ctx, target.Route, target.Provider, target.Type, target.Representation, target.Scope, address, operation,
	)
	if operation == OperationGet && ErrorCode(err) == errorCodeUnsupported {
		return pointReadUnsupported()
	}
	if err != nil {
		return err
	}
	foundBinding := false
	for _, candidate := range descriptor.Representations {
		if candidate.ID == target.Representation && candidate == request.Binding.Representation {
			foundBinding = true
			break
		}
	}
	if !foundBinding {
		obs.Reject(ctx, lifecycleLogger(), "open_source", "RESET_REQUIRED", "reason", "binding_changed", "source_id", request.SessionID)
		sourceResetRequired(ctx, "binding_changed")
		return NewError("RESET_REQUIRED", "Source binding changed.")
	}
	point, getter := request.Point, registration
	if point != nil {
		if getter, err = c.pointGetter(ctx, request, descriptor, registration, operation); err != nil {
			return err
		}
	}
	sourceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	fenced := &controllerSourceEmitter[T]{
		controller: c, route: target.Route, descriptor: descriptor, request: request, target: target,
		binding: request.Binding.Representation, emitter: emitter, cancel: cancel, streamCtx: streamCtx, leaseCtx: ctx,
		updates: operation == OperationSourceUpdates, point: point, catalogChanges: catalogChanges,
	}
	if operation == OperationSourceUpdates {
		var representation Representation
		for _, candidate := range descriptor.Representations {
			if candidate.ID == target.Representation {
				representation = candidate
				break
			}
		}
		sourceRequest := SourceRequest{Target: target, Representation: representation, Limits: request.Limits}
		if point != nil {
			watched := *point
			watched.Scope = slices.Clone(point.Scope)
			sourceRequest.Point = &watched
		}
		endOpen(nil)
		err = registration.Source(sourceCtx, client, sourceRequest, fenced)
		if fenced.reset.Load() {
			return nil
		}
		if ctx.Err() != nil && streamCtx.Err() == nil {
			return fenced.bindingReset(streamCtx)
		}
		if err == nil {
			// A transient catalog failure cannot turn an otherwise completed
			// source into a terminal failure. A selected-contract mismatch emits
			// bindingChanged; otherwise the transport emits sourceInvalidated.
			if catalogErr := fenced.checkCatalog(ctx); catalogErr != nil {
				lifecycleLogger().Debugw(ctx, "source completion catalog check failed", "source_id", request.SessionID, "error_code", obs.ErrorCode(catalogErr, ErrorCode(catalogErr)))
			}
			return nil
		}
		return err
	}
	if point != nil {
		snapshotItems, err = fenced.readPoint(ctx, client, getter, *point)
		pages = 1
		return err
	}
	size := request.Limits.MaxBatchItems
	if size > MaxPageRecords {
		size = MaxPageRecords
	}
	var cursor *string
	seen := make(map[string]struct{})
	coverage := SourceCoverage{Enumeration: EnumerationExhausted, Consistency: ConsistencyPointInTime, Limitations: []string{}}
	var revision *string
	pages = 0
	for {
		var page SourcePage
		if operation == OperationEnumerate {
			page, err = registration.Enumerate(ctx, client, EnumerateRequest{Target: target, PageSize: size, Cursor: cursor})
		} else {
			query := NativeQueryRequest{Target: target, Language: request.Acquisition.Language, Query: *request.Acquisition.Query, PageSize: size, Cursor: cursor}
			if err = ValidateNativeQueryInput(descriptor, query); err != nil {
				return err
			}
			page, err = registration.NativeQuery(ctx, client, query)
		}
		if err != nil {
			return err
		}
		if err = fenced.checkCatalog(ctx); err != nil {
			if fenced.reset.Load() {
				return nil
			}
			return err
		}
		if page, err = admitPage(ctx, string(operation), page, descriptor, target, size); err != nil {
			return err
		}
		pages++
		lifecycleLogger().Debugw(ctx, "source page received", "source_id", request.SessionID, "pages", pages, "records", len(page.Records))
		if page.Coverage.Kind == "unknown" {
			coverage.Enumeration = EnumerationUnknown
		} else if page.Coverage.Kind == "partial" && coverage.Enumeration != EnumerationUnknown {
			coverage.Enumeration = EnumerationPartial
		}
		if page.Coverage.Reason != "" {
			reason := page.Coverage.Reason
			found := false
			for _, existing := range coverage.Limitations {
				if existing == reason {
					found = true
					break
				}
			}
			if !found && len(coverage.Limitations) < MaxSourceLimitations {
				coverage.Limitations = append(coverage.Limitations, reason)
			}
		}
		if page.Consistency != ConsistencyPointInTime {
			coverage.Consistency = ConsistencyBestEffort
		}
		if pages == 1 {
			revision = page.SourceRevision
		} else if revision == nil || page.SourceRevision == nil || *revision != *page.SourceRevision {
			coverage.Consistency = ConsistencyBestEffort
		}
		observations := make([]SourceObservation, len(page.Records))
		for i := range page.Records {
			if page.Records[i].Representation != request.Binding.Representation {
				sourceResetRequired(ctx, "record_representation_changed")
				return NewError("RESET_REQUIRED", "Source binding changed.")
			}
			observations[i] = SourceObservation{Record: CompactSourceRecord(page.Records[i]), Derived: page.Records[i].Derived}
		}
		snapshotItems += len(observations)
		if len(observations) != 0 {
			if err = fenced.Snapshot(ctx, observations); err != nil {
				return err
			}
		}
		if page.NextCursor == nil {
			break
		}
		if _, ok := seen[*page.NextCursor]; ok {
			return NewError("PROVIDER_ERROR", "Source repeated a cursor.")
		}
		seen[*page.NextCursor] = struct{}{}
		cursor = page.NextCursor
	}
	return fenced.EndSnapshot(ctx, coverage, ContinuityNotApplicable)
}

// sourceOperation is the operation a source open acquires with: a point
// snapshot reads by ID and never lists.
func sourceOperation(request SourceOpenRequest) Operation {
	switch {
	case request.Mode == SourceModeSnapshotAndUpdates:
		return OperationSourceUpdates
	case request.Acquisition.Kind == SourceAcquisitionNativeQuery:
		return OperationNativeQuery
	case request.Point != nil:
		return OperationGet
	default:
		return OperationEnumerate
	}
}

// pointGetter checks that a point read's scope names exactly its point and
// returns the registration that reads it by ID, admitted for the point's own
// scope. A point read is never listed: a type that cannot read one record by its
// ID refuses it.
func (c *Controller[T]) pointGetter(
	ctx context.Context, request SourceOpenRequest, descriptor ResourceType,
	admitted *Registration[T], operation Operation,
) (*Registration[T], error) {
	if err := checkPointRead(request, descriptor); err != nil {
		return nil, err
	}
	if operation == OperationGet {
		return admitted, nil
	}
	target := request.Target
	getter, _, err := c.resolve(
		ctx, target.Route, target.Provider, target.Type, target.Representation, target.Scope, request.Point, OperationGet,
	)
	if ErrorCode(err) == errorCodeUnsupported {
		return nil, pointReadUnsupported()
	}
	return getter, err
}

type controllerSourceEmitter[T any] struct {
	controller *Controller[T]
	route      AccessRoute
	descriptor ResourceType
	request    SourceOpenRequest
	target     ReadTarget
	binding    Representation
	emitter    SourceEmitter
	reset      atomic.Bool
	cancel     context.CancelFunc
	streamCtx  context.Context
	leaseCtx   context.Context
	updates    bool
	mu         sync.Mutex
	// catalogChanges is the count of catalog changes this source was last checked at.
	catalogChanges uint64
	derivedDropped atomic.Bool
	// point is the one record a point read delivers; nil for a collection.
	point *ResourceAddress
}

// admitDerived reports whether derived fits the admitted type's declared facts,
// link relations and bounds. A provider's Derived that does not is dropped with
// a log and the observation still flows: derived facts never fail a source.
// The first drop of a session logs a warning, later ones debug.
func (e *controllerSourceEmitter[T]) admitDerived(
	ctx context.Context, address ResourceAddress, derived DerivedFacts,
) bool {
	err := ValidateDerivedFactsOf(address, e.descriptor, derived)
	if err == nil {
		return true
	}
	logDerivedDrop(ctx, e.derivedDropped.CompareAndSwap(false, true), "source", e.descriptor, err, "source_id", e.request.SessionID)
	return false
}

// admitRecordDerived drops a record's Derived that fails the descriptor's
// declared facts, link relations or bounds; the record itself is kept.
func admitRecordDerived(ctx context.Context, operation string, descriptor ResourceType, record Record) Record {
	if record.Derived == nil {
		return record
	}
	if err := ValidateDerivedFactsOf(record.Reference.Address, descriptor, *record.Derived); err != nil {
		logDerivedDrop(ctx, true, operation, descriptor, err)
		record.Derived = nil
	}
	return record
}

// admitRecordResult checks a Get or Mutate record with check after admitting
// its derived facts. A Derived without which a failing record passes, or that
// alone takes the record's response past the wire's byte limit, is dropped
// with a log: derived facts never fail the record carrying them.
func admitRecordResult(
	ctx context.Context,
	operation string,
	descriptor ResourceType,
	record Record,
	check func(Record) error,
) (Record, error) {
	record = admitRecordDerived(ctx, operation, descriptor, record)
	err := check(record)
	if err == nil && record.Derived != nil {
		err = recordFrameBudget(record)
	}
	if err == nil || record.Derived == nil {
		return record, err
	}
	base := record
	base.Derived = nil
	if check(base) != nil || recordFrameBudget(base) != nil {
		return record, err
	}
	logDerivedDrop(ctx, true, operation, descriptor, err)
	return base, nil
}

// recordFrameBudget checks that the Response carrying record, version and
// record field included, fits the wire's byte limit.
func recordFrameBudget(record Record) error {
	if 2+messageFieldSize(recordWireSize(record)) > MaxMessageBytes {
		return limited("record frame byte limit")
	}
	return nil
}

// admitPageDerived drops record Derived values that fail the descriptor,
// logging once per page. The provider's records are never modified: a page
// with a drop gets its own record slice.
func admitPageDerived(ctx context.Context, operation string, descriptor ResourceType, page SourcePage) SourcePage {
	copied := false
	for i := range page.Records {
		derived := page.Records[i].Derived
		if derived == nil {
			continue
		}
		err := ValidateDerivedFactsOf(page.Records[i].Reference.Address, descriptor, *derived)
		if err == nil {
			continue
		}
		if !copied {
			page.Records, copied = slices.Clone(page.Records), true
			logDerivedDrop(ctx, true, operation, descriptor, err)
		}
		page.Records[i].Derived = nil
	}
	return page
}

// admitPage checks a provider page like checkPage after admitting its records'
// derived facts. When derived facts alone take the page over its budget, every
// record's are dropped with a log: derived facts never fail the page.
func admitPage(
	ctx context.Context,
	operation string,
	page SourcePage,
	descriptor ResourceType,
	target ReadTarget,
	size uint32,
) (SourcePage, error) {
	page = admitPageDerived(ctx, operation, descriptor, page)
	err := ValidateSourcePage(page)
	if err != nil {
		if base, carried := pageWithoutDerived(page); carried && ValidateSourcePage(base) == nil {
			logDerivedDrop(ctx, true, operation, descriptor, err)
			page, err = base, nil
		}
	}
	if err != nil {
		return SourcePage{}, admissionPageInvalid(ctx, target, "page_shape", err)
	}
	if err = checkPageRecords(ctx, page, descriptor, target, size); err != nil {
		return SourcePage{}, err
	}
	return page, nil
}

// pageWithoutDerived returns page without its records' derived facts and
// whether any record carried them; the provider's records are never modified.
func pageWithoutDerived(page SourcePage) (SourcePage, bool) {
	carried := false
	for i := range page.Records {
		if page.Records[i].Derived == nil {
			continue
		}
		if !carried {
			page.Records, carried = slices.Clone(page.Records), true
		}
		page.Records[i].Derived = nil
	}
	return page, carried
}

func logDerivedDrop(ctx context.Context, warn bool, operation string, descriptor ResourceType, err error, extra ...any) {
	fields := append([]any{"operation", operation, "resource_type", descriptor.Type, "error_code", ErrorCode(err), "reason", err.Error()}, extra...)
	if warn {
		lifecycleLogger().Warnw(ctx, "provider derived facts dropped", fields...)
	} else {
		lifecycleLogger().Debugw(ctx, "provider derived facts dropped", fields...)
	}
}

func (e *controllerSourceEmitter[T]) bindingReset(ctx context.Context) error {
	sourceResetRequired(ctx, "binding_changed")
	err := e.emitter.Reset(e.streamCtx, SourceResetBindingChanged, "Source binding changed.")
	e.reset.Store(true)
	e.cancel()
	return err
}
func (e *controllerSourceEmitter[T]) checkCatalog(ctx context.Context) error {
	catalog, err := e.controller.Catalog(ctx, CatalogRequest{Route: e.route})
	if err != nil {
		return err
	}
	if err = CheckSourceCatalog(ctx, catalog, e.request, e.descriptor); err != nil {
		if ErrorCode(err) != "RESET_REQUIRED" {
			return err
		}
		if resetErr := e.bindingReset(ctx); resetErr != nil {
			return resetErr
		}
		return NewError("RESET_REQUIRED", "Source binding changed.")
	}
	return nil
}
func (e *controllerSourceEmitter[T]) fence(ctx context.Context) error {
	if e.leaseCtx.Err() != nil && e.streamCtx.Err() == nil {
		if err := e.bindingReset(ctx); err != nil {
			return err
		}
		return NewError("RESET_REQUIRED", "Source binding changed.")
	}
	if !e.updates {
		return ctx.Err()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	changes := e.controller.catalogChanges.Load()
	if changes == e.catalogChanges {
		return ctx.Err()
	}
	checkCtx, cancel := context.WithTimeout(ctx, sourceCatalogCheckTimeout)
	defer cancel()
	if err := e.checkCatalog(checkCtx); err != nil {
		return err
	}
	e.catalogChanges = changes
	return nil
}

// readPoint answers a point read that does not follow with one Get: the record,
// or, when the provider answers a typed NOT_FOUND, an exhausted snapshot with
// nothing in it, which is how a source says the record is not there. Any other
// failure fails the source. It returns the number of records delivered.
func (e *controllerSourceEmitter[T]) readPoint(
	ctx context.Context, client *T, getter *Registration[T], point ResourceAddress,
) (int, error) {
	reference := ResourceReference{Address: point}
	request := GetRequest{Route: e.target.Route, Reference: reference, Representation: e.target.Representation}
	record, err := getter.Get(ctx, client, request)
	err = e.controller.classify(getter, err)
	missing := ErrorCode(err) == "NOT_FOUND"
	if err != nil && !missing {
		return 0, err
	}
	if err = e.checkCatalog(ctx); err != nil {
		if e.reset.Load() {
			return 0, nil
		}
		return 0, err
	}
	coverage := SourceCoverage{
		Enumeration: EnumerationExhausted, Consistency: ConsistencyPointInTime, Limitations: []string{},
	}
	if missing {
		return 0, e.EndSnapshot(ctx, coverage, ContinuityNotApplicable)
	}
	record, err = admitRecordResult(ctx, "get", e.descriptor, record, func(r Record) error {
		return checkRecord(r, e.descriptor, point.Provider, point.Authority, request.Representation, &reference, nil)
	})
	if err != nil {
		return 0, err
	}
	if record.Representation != e.binding {
		sourceResetRequired(ctx, "record_representation_changed")
		return 0, NewError("RESET_REQUIRED", "Source binding changed.")
	}
	observation := SourceObservation{Record: CompactSourceRecord(record), Derived: record.Derived}
	if err = e.Snapshot(ctx, []SourceObservation{observation}); err != nil {
		return 0, err
	}
	return 1, e.EndSnapshot(ctx, coverage, ContinuityNotApplicable)
}

func (e *controllerSourceEmitter[T]) Snapshot(ctx context.Context, observations []SourceObservation) error {
	if err := e.fence(ctx); err != nil {
		return err
	}
	if e.point != nil {
		// Other records never reach the host, nor are they checked: a Source that
		// list-watches the collection that holds the record is not at fault. A batch
		// left empty still goes on, so the transport opens the session with its begin.
		observations = PointObservations(*e.point, observations)
	}
	expected := e.binding
	admitted, copied := observations, false
	for i := range observations {
		if observations[i].Record.Representation != expected {
			sourceResetRequired(ctx, "record_representation_changed")
			return NewError("RESET_REQUIRED", "Source binding changed.")
		}
		address := observations[i].Record.Reference.Address
		if derived := observations[i].Derived; derived != nil && !e.admitDerived(ctx, address, *derived) {
			if !copied {
				admitted, copied = slices.Clone(observations), true
			}
			admitted[i].Derived = nil
		}
		if err := checkSourceObservation(e.descriptor, e.target, admitted[i]); err != nil {
			return err
		}
	}
	return e.emitter.Snapshot(ctx, admitted)
}
func (e *controllerSourceEmitter[T]) EndSnapshot(ctx context.Context, coverage SourceCoverage, continuity string) error {
	if err := e.fence(ctx); err != nil {
		return err
	}
	return e.emitter.EndSnapshot(ctx, coverage, continuity)
}
func (e *controllerSourceEmitter[T]) Changes(ctx context.Context, changes []SourceChange, coverage *SourceCoverage) error {
	if err := e.fence(ctx); err != nil {
		return err
	}
	if e.point != nil {
		if changes = PointChanges(*e.point, changes); len(changes) == 0 && coverage == nil {
			return nil
		}
	}
	expected := e.binding
	admitted, copied := changes, false
	for i, change := range changes {
		switch change.Kind {
		case SourceChangeUpsert:
			if change.Observation == nil || change.Reference != nil || change.SourceRevision != nil {
				return NewError("PROVIDER_ERROR", "invalid source upsert")
			}
			if change.Observation.Record.Representation != expected {
				sourceResetRequired(ctx, "record_representation_changed")
				return NewError("RESET_REQUIRED", "Source binding changed.")
			}
			observation := change.Observation
			address := observation.Record.Reference.Address
			if observation.Derived != nil && !e.admitDerived(ctx, address, *observation.Derived) {
				if !copied {
					admitted, copied = slices.Clone(changes), true
				}
				stripped := *observation
				stripped.Derived = nil
				admitted[i].Observation, observation = &stripped, &stripped
			}
			if err := checkSourceObservation(e.descriptor, e.target, *observation); err != nil {
				return err
			}
		case SourceChangeRemove:
			if change.Reference == nil || change.Observation != nil {
				return NewError("PROVIDER_ERROR", "invalid source removal")
			}
			if err := token(change.SourceRevision); err != nil {
				return NewError("PROVIDER_ERROR", "invalid source removal")
			}
			if err := checkSourceReference(e.descriptor, e.target, *change.Reference); err != nil {
				return err
			}
		default:
			return NewError("PROVIDER_ERROR", "invalid source change")
		}
	}
	return e.emitter.Changes(ctx, admitted, coverage)
}
func (e *controllerSourceEmitter[T]) Reset(ctx context.Context, reason, message string) error {
	if err := e.fence(ctx); err != nil {
		return err
	}
	err := e.emitter.Reset(ctx, reason, message)
	if err == nil {
		e.reset.Store(true)
	}
	return err
}

var _ SourceProvider = (*Controller[struct{}])(nil)
