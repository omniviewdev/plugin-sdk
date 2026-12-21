package resourcev2

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"
)

// pointReadType is a type whose records live in a team and are named by a name
// dimension that selects their ID; label is a selection the ID does not imply.
func pointReadType() ResourceType {
	anyScope := QueryScope{
		{Dimension: "team", Match: ScopeAny},
		{Dimension: "name", Match: ScopeAny},
		{Dimension: "label", Match: ScopeAny},
	}
	return ResourceType{
		Type:               "opaque/type",
		IdentityDimensions: []Dimension{{Name: "team"}},
		QueryDimensions:    []Dimension{{Name: "team"}, {Name: "name", SelectsID: true}, {Name: "label"}},
		Representations:    []Representation{controllerRepresentation()},
		Capabilities: []Capability{
			{Operation: OperationGet, Scope: anyScope},
			{Operation: OperationEnumerate, Scope: anyScope},
			{Operation: OperationSourceUpdates, Scope: anyScope, Guarantee: ContinuityBestEffort},
		},
	}
}

func pointReadAddress(id string) ResourceAddress {
	return ResourceAddress{
		Provider: "test", Authority: "authority", Type: "opaque/type",
		Scope: []ScopeEntry{{Dimension: "team", Value: "blue"}}, ID: id,
	}
}

func pointReadRecord(id string) Record {
	record := controllerRecord()
	record.Reference = ResourceReference{Address: pointReadAddress(id)}
	return record
}

func pointReadPage(ids ...string) SourcePage {
	records := make([]Record, len(ids))
	for i, id := range ids {
		records[i] = pointReadRecord(id)
	}
	return SourcePage{
		Records: records, Count: Count{Kind: "unknown"},
		Coverage: Coverage{Kind: "complete", Paths: []string{}}, Consistency: ConsistencyPointInTime,
	}
}

func pointReadController(t *testing.T, registration Registration[string]) *Controller[string] {
	t.Helper()
	return pointReadControllerWith(t, pointReadType, registration)
}

// pointReadControllerWith serves the type describe returns on each catalog read.
func pointReadControllerWith(
	t *testing.T, describe func() ResourceType, registration Registration[string],
) *Controller[string] {
	t.Helper()
	registration.Type = "opaque/type"
	return newTestController(t, Config[string]{
		Catalog: func(context.Context, CatalogRequest) (Catalog, error) {
			return Catalog{
				Provider: "test", Revision: "catalog-1", Coverage: Coverage{Kind: "complete", Paths: []string{}},
				Types: []ResourceType{describe()},
			}, nil
		},
		Registrations: []Registration[string]{registration},
	})
}

func pointReadScope(t *testing.T, id string) QueryScope {
	t.Helper()
	scope, err := ScopeForPointRead(pointReadAddress(id), pointReadType())
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

// pointReadOpen opens scope; a nil point opens it as a collection.
func pointReadOpen(mode string, scope QueryScope, point *ResourceAddress) SourceOpenRequest {
	target := controllerTarget()
	target.Scope = scope
	return SourceOpenRequest{
		SessionID: "session", Generation: "generation", Target: target, Mode: mode,
		Acquisition: SourceAcquisition{Kind: SourceAcquisitionEnumerate},
		Limits:      SourceLimits{MaxFrameBytes: 64 << 10, MaxBatchItems: 8},
		Binding:     RepresentationBinding{Representation: controllerRepresentation()},
		Point:       point,
	}
}

// pointEmitter records what a source delivers toward the host.
type pointEmitter struct {
	observations []SourceObservation
	snapshots    int
	changes      [][]SourceChange
	ended        bool
	coverage     SourceCoverage
	continuity   string
	reset        string
}

func (e *pointEmitter) Snapshot(_ context.Context, observations []SourceObservation) error {
	e.snapshots++
	e.observations = append(e.observations, observations...)
	return nil
}

func (e *pointEmitter) EndSnapshot(_ context.Context, coverage SourceCoverage, continuity string) error {
	e.ended, e.coverage, e.continuity = true, coverage, continuity
	return nil
}

func (e *pointEmitter) Changes(_ context.Context, changes []SourceChange, _ *SourceCoverage) error {
	e.changes = append(e.changes, changes)
	return nil
}

func (e *pointEmitter) Reset(_ context.Context, reason, _ string) error {
	e.reset = reason
	return nil
}

// ids lists the IDs of the observations the host received.
func (e *pointEmitter) ids() []string {
	ids := make([]string, len(e.observations))
	for i := range e.observations {
		ids[i] = e.observations[i].Record.Reference.Address.ID
	}
	return ids
}

type pointReadCalls struct{ gets, enumerates, sources atomic.Int32 }

// registration serves get and enumerate, counting each call; enumerate answers
// with two records, as a list of the whole collection would.
func (calls *pointReadCalls) registration(t *testing.T, get func(GetRequest) (Record, error)) Registration[string] {
	t.Helper()
	return Registration[string]{
		Get: func(_ context.Context, _ *string, request GetRequest) (Record, error) {
			calls.gets.Add(1)
			return get(request)
		},
		Enumerate: func(context.Context, *string, EnumerateRequest) (SourcePage, error) {
			calls.enumerates.Add(1)
			return pointReadPage("widget-a", "widget-b"), nil
		},
	}
}

// want fails t unless get and enumerate were called exactly so often.
func (calls *pointReadCalls) want(t *testing.T, gets, enumerates int32) {
	t.Helper()
	if calls.gets.Load() != gets || calls.enumerates.Load() != enumerates {
		t.Fatalf("get called %d times and enumerate %d times, want %d and %d",
			calls.gets.Load(), calls.enumerates.Load(), gets, enumerates)
	}
}

// openPoint opens a point read of the one record id in mode.
func openPoint(t *testing.T, c *Controller[string], mode, id string, emitter SourceEmitter) error {
	t.Helper()
	ctx := acceptedControllerContext(context.Background(), t, c)
	point := pointReadAddress(id)
	return c.OpenSource(ctx, pointReadOpen(mode, pointReadScope(t, id), &point), emitter)
}

type classifyAs string

func (code classifyAs) ClassifyError(error) error { return NewError(string(code), "classified") }

func TestPointReadGetsTheOneRecordAndNeverLists(t *testing.T) {
	calls := &pointReadCalls{}
	c := pointReadController(t, calls.registration(t, func(request GetRequest) (Record, error) {
		if !sameAddress(request.Reference.Address, pointReadAddress("widget-a")) ||
			request.Route != controllerTarget().Route || request.Representation != "document" {
			t.Errorf("get request = %+v", request)
		}
		return pointReadRecord("widget-a"), nil
	}))
	emitter := &pointEmitter{}
	if err := openPoint(t, c, SourceModeSnapshot, "widget-a", emitter); err != nil {
		t.Fatal(err)
	}
	calls.want(t, 1, 0)
	if !reflect.DeepEqual(emitter.ids(), []string{"widget-a"}) || !emitter.ended ||
		emitter.coverage.Enumeration != EnumerationExhausted || emitter.coverage.Consistency != ConsistencyPointInTime ||
		emitter.continuity != ContinuityNotApplicable {
		t.Fatalf("delivered %v, ended %v, coverage %+v, continuity %q",
			emitter.ids(), emitter.ended, emitter.coverage, emitter.continuity)
	}
}

// A record that is not there is an exhausted snapshot with nothing in it, which
// the host reads as not found; a failure of any other kind fails the source.
func TestPointReadOfAMissingRecord(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		classifier ErrorClassifier
		code       string
	}{
		{"typed not found", NewError("NOT_FOUND", "gone"), nil, ""},
		{"native not found the registration classifies", errors.New("native: gone"), classifyAs("NOT_FOUND"), ""},
		{"denied", NewError("PERMISSION_DENIED", "denied"), nil, "PERMISSION_DENIED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := &pointReadCalls{}
			registration := calls.registration(t, func(GetRequest) (Record, error) { return Record{}, tc.err })
			registration.ErrorClassifier = tc.classifier
			c := pointReadController(t, registration)
			emitter := &pointEmitter{}
			err := openPoint(t, c, SourceModeSnapshot, "widget-z", emitter)
			calls.want(t, 1, 0)
			if tc.code != "" {
				assertControllerCode(t, err, tc.code)
				if emitter.ended {
					t.Fatal("a failed point read ended its snapshot")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(emitter.observations) != 0 || !emitter.ended || emitter.coverage.Enumeration != EnumerationExhausted {
				t.Fatalf("delivered %v, ended %v, coverage %+v", emitter.ids(), emitter.ended, emitter.coverage)
			}
		})
	}
}

// A point read never falls back to listing: a type that cannot read one record
// by its ID refuses the point scope, whether the source follows or not.
func TestPointReadRefusesATypeWithoutReadByID(t *testing.T) {
	for _, mode := range []string{SourceModeSnapshot, SourceModeSnapshotAndUpdates} {
		t.Run(mode, func(t *testing.T) {
			calls := &pointReadCalls{}
			registration := calls.registration(t, nil)
			registration.Get = nil
			registration.Source = func(context.Context, *string, SourceRequest, SourceEmitter) error {
				calls.sources.Add(1)
				return nil
			}
			c := pointReadController(t, registration)
			assertControllerCode(t, openPoint(t, c, mode, "widget-a", &pointEmitter{}), "UNSUPPORTED")
			if calls.enumerates.Load() != 0 || calls.sources.Load() != 0 {
				t.Fatalf("enumerate called %d times and source %d times, want none",
					calls.enumerates.Load(), calls.sources.Load())
			}
		})
	}
}

func TestCollectionScopesStillList(t *testing.T) {
	collection, err := ScopeForAddress(pointReadAddress("widget-a"), pointReadType())
	if err != nil {
		t.Fatal(err)
	}
	two := []string{"widget-a", "widget-b"}
	labelled := []string{"blue"}
	twoNames := pointReadScope(t, "widget-a")
	twoNames[1].Values = &two
	withLabel := pointReadScope(t, "widget-a")
	withLabel[2] = ScopeConstraint{Dimension: "label", Match: ScopeOneOf, Values: &labelled}
	for _, tc := range []struct {
		name  string
		scope QueryScope
	}{
		{"the name any", collection},
		{"two names", twoNames},
		{"a name and a selection the ID does not imply", withLabel},
		{"one name opened without a point, as a host that predates point reads opens it", pointReadScope(t, "widget-a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := &pointReadCalls{}
			c := pointReadController(t, calls.registration(t, func(GetRequest) (Record, error) {
				return pointReadRecord("widget-a"), nil
			}))
			ctx := acceptedControllerContext(context.Background(), t, c)
			emitter := &pointEmitter{}
			if openErr := c.OpenSource(ctx, pointReadOpen(SourceModeSnapshot, tc.scope, nil), emitter); openErr != nil {
				t.Fatal(openErr)
			}
			calls.want(t, 0, 1)
			if len(emitter.observations) != 2 {
				t.Fatalf("delivered %v", emitter.ids())
			}
		})
	}
}

func pointUpsert(id string) SourceChange {
	observation := SourceObservation{Record: CompactSourceRecord(pointReadRecord(id))}
	return SourceChange{Kind: SourceChangeUpsert, Observation: &observation}
}

func pointRemove(id string) SourceChange {
	return SourceChange{Kind: SourceChangeRemove, Reference: &ResourceReference{Address: pointReadAddress(id)}}
}

// listWatch is a Source that cannot watch one record: it emits the snapshot and
// changes of the whole team, widget-a among them.
func listWatch(ctx context.Context, emitter SourceEmitter) error {
	page := pointReadPage("widget-b", "widget-a", "widget-c")
	observations := make([]SourceObservation, len(page.Records))
	for i := range page.Records {
		observations[i] = SourceObservation{Record: CompactSourceRecord(page.Records[i])}
	}
	if err := emitter.Snapshot(ctx, observations); err != nil {
		return err
	}
	if err := emitter.Snapshot(ctx, observations[2:]); err != nil {
		return err
	}
	coverage := SourceCoverage{
		Enumeration: EnumerationExhausted, Consistency: ConsistencyBestEffort, Limitations: []string{},
	}
	if err := emitter.EndSnapshot(ctx, coverage, ContinuityBestEffort); err != nil {
		return err
	}
	for _, batch := range [][]SourceChange{
		{pointUpsert("widget-b"), pointUpsert("widget-a")}, {pointRemove("widget-c")}, {pointRemove("widget-a")},
	} {
		if err := emitter.Changes(ctx, batch, nil); err != nil {
			return err
		}
	}
	return nil
}

// A followed point read hands the Source the one address to watch, and whatever
// the Source emits of other records, as a list-watch of the collection would,
// never reaches the host.
func TestPointReadFollowDeliversOnlyTheOneRecord(t *testing.T) {
	calls := &pointReadCalls{}
	registration := calls.registration(t, func(GetRequest) (Record, error) { return pointReadRecord("widget-a"), nil })
	registration.Source = func(ctx context.Context, _ *string, request SourceRequest, emitter SourceEmitter) error {
		calls.sources.Add(1)
		if request.Point == nil || !sameAddress(*request.Point, pointReadAddress("widget-a")) {
			t.Errorf("source point = %+v", request.Point)
		}
		return listWatch(ctx, emitter)
	}
	c := pointReadController(t, registration)
	emitter := &pointEmitter{}
	if err := openPoint(t, c, SourceModeSnapshotAndUpdates, "widget-a", emitter); err != nil {
		t.Fatal(err)
	}
	calls.want(t, 0, 0)
	if calls.sources.Load() != 1 {
		t.Fatalf("source called %d times, want 1", calls.sources.Load())
	}
	if !reflect.DeepEqual(emitter.ids(), []string{"widget-a"}) || !emitter.ended {
		t.Fatalf("snapshot delivered %v, ended %v", emitter.ids(), emitter.ended)
	}
	// A batch of other records alone still reaches the transport, empty, so it can
	// open the session with its begin.
	if emitter.snapshots != 2 {
		t.Fatalf("snapshot batches forwarded = %d, want 2", emitter.snapshots)
	}
	if len(emitter.changes) != 2 || len(emitter.changes[0]) != 1 || len(emitter.changes[1]) != 1 ||
		emitter.changes[0][0].Kind != SourceChangeUpsert ||
		!sameAddress(emitter.changes[0][0].Observation.Record.Reference.Address, pointReadAddress("widget-a")) ||
		emitter.changes[1][0].Kind != SourceChangeRemove ||
		!sameAddress(emitter.changes[1][0].Reference.Address, pointReadAddress("widget-a")) {
		t.Fatalf("changes delivered = %+v", emitter.changes)
	}
}

func TestScopeForPointRead(t *testing.T) {
	address := pointReadAddress("widget-a")
	scope := pointReadScope(t, "widget-a")
	blue, name := []string{"blue"}, []string{"widget-a"}
	want := QueryScope{
		{Dimension: "team", Match: ScopeOneOf, Values: &blue},
		{Dimension: "name", Match: ScopeOneOf, Values: &name},
		{Dimension: "label", Match: ScopeAny},
	}
	if !reflect.DeepEqual(scope, want) {
		t.Fatalf("point scope = %+v", scope)
	}
	target := controllerTarget()
	target.Scope = scope
	if got, ok := PointReadAddress(target, pointReadType()); !ok || !sameAddress(got, address) {
		t.Fatalf("point read address = %+v, %v", got, ok)
	}

	// A type that declares no dimension selecting an ID keeps the collection scope.
	descriptor := pointReadType()
	descriptor.QueryDimensions[1].SelectsID = false
	collection, err := ScopeForAddress(address, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	scope, err = ScopeForPointRead(address, descriptor)
	if err != nil || !reflect.DeepEqual(scope, collection) {
		t.Fatalf("scope = %+v, %v, want %+v", scope, err, collection)
	}
	target.Scope = want
	if _, ok := PointReadAddress(target, descriptor); ok {
		t.Fatal("a type without a dimension that selects an ID was read by ID")
	}
}

func TestValidateCatalogHoldsSelectsIDToItsRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*ResourceType)
		valid  bool
	}{
		{"one query dimension", func(*ResourceType) {}, true},
		{"an identity dimension", func(r *ResourceType) { r.IdentityDimensions[0].SelectsID = true }, false},
		{"a query dimension that is also an identity one", func(r *ResourceType) {
			r.QueryDimensions[0].SelectsID = true
			r.QueryDimensions[1].SelectsID = false
		}, false},
		{"two query dimensions", func(r *ResourceType) { r.QueryDimensions[2].SelectsID = true }, false},
		{"an identity dimension the query leaves out", func(r *ResourceType) {
			r.IdentityDimensions = append(r.IdentityDimensions, Dimension{Name: "region"})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			descriptor := pointReadType()
			tc.change(&descriptor)
			err := ValidateCatalog(Catalog{
				Provider: "test", Revision: "catalog-1", Coverage: Coverage{Kind: "complete", Paths: []string{}},
				Types: []ResourceType{descriptor},
			})
			if (err == nil) != tc.valid {
				t.Fatalf("ValidateCatalog = %v, want valid %v", err, tc.valid)
			}
		})
	}
}

func restrictedToWidgetA() QueryScope {
	only := []string{"widget-a"}
	return QueryScope{
		{Dimension: "team", Match: ScopeAny},
		{Dimension: "name", Match: ScopeOneOf, Values: &only},
		{Dimension: "label", Match: ScopeAny},
	}
}

// A read by ID admitted only for the requested ID, by the catalog or by the
// registration, serves the point: the ID is not widened back to any.
func TestPointReadAdmitsGetForThePointScope(t *testing.T) {
	for _, tc := range []struct {
		name         string
		capability   bool
		registration bool
	}{
		{"a get capability for that ID", true, false},
		{"a get registration for that ID", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := &pointReadCalls{}
			registration := calls.registration(t, func(GetRequest) (Record, error) { return pointReadRecord("widget-a"), nil })
			describe := pointReadType
			if tc.capability {
				describe = func() ResourceType {
					d := pointReadType()
					d.Capabilities[0].Scope = restrictedToWidgetA()
					return d
				}
			}
			if tc.registration {
				registration.Scope = restrictedToWidgetA()
			}
			c := pointReadControllerWith(t, describe, registration)
			emitter := &pointEmitter{}
			if err := openPoint(t, c, SourceModeSnapshot, "widget-a", emitter); err != nil {
				t.Fatal(err)
			}
			calls.want(t, 1, 0)
		})
	}
}

// A type that reads by ID and does not list serves a point snapshot. Its
// controller states source sessions as before, by what lists or follows: a
// point read is admitted by its read by ID, not by that trait.
func TestPointReadOfATypeThatOnlyReadsByID(t *testing.T) {
	calls := &pointReadCalls{}
	registration := calls.registration(t, func(GetRequest) (Record, error) { return pointReadRecord("widget-a"), nil })
	registration.Enumerate = nil
	c := pointReadControllerWith(t, func() ResourceType {
		d := pointReadType()
		d.Capabilities = d.Capabilities[:1]
		return d
	}, registration)
	emitter := &pointEmitter{}
	if err := openPoint(t, c, SourceModeSnapshot, "widget-a", emitter); err != nil {
		t.Fatal(err)
	}
	calls.want(t, 1, 0)
	if !reflect.DeepEqual(emitter.ids(), []string{"widget-a"}) {
		t.Fatalf("delivered %v", emitter.ids())
	}
}

// A controller that only reads by ID, with an inert legacy update declaration,
// keeps the catalog its host admitted before point reads.
func TestAGetOnlyControllerKeepsItsLegacyCatalog(t *testing.T) {
	describe := func() ResourceType {
		d := controllerTypeWithoutPoint()
		d.Capabilities = []Capability{
			{Operation: OperationGet, Scope: QueryScope{}},
			{Operation: "update", Scope: QueryScope{}, Guarantee: ContinuityBestEffort},
		}
		return d
	}
	c := pointReadControllerWith(t, describe, Registration[string]{
		Get: func(context.Context, *string, GetRequest) (Record, error) { return controllerRecord(), nil },
	})
	ctx := context.Background()
	catalog, err := c.Catalog(ctx, CatalogRequest{Route: controllerTarget().Route})
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateProviderCatalog(ctx, c, catalog); err != nil {
		t.Fatalf("a get-only controller with a legacy update declaration = %v", err)
	}
}

func controllerTypeWithoutPoint() ResourceType {
	return ResourceType{
		Type: "opaque/type", IdentityDimensions: []Dimension{}, QueryDimensions: []Dimension{},
		Representations: []Representation{controllerRepresentation()},
	}
}

// The point of an open counts toward the open's wire limit: an ID that fits once
// in the scope may not fit twice.
func TestSourceOpenWireSizeCountsThePoint(t *testing.T) {
	id := strings.Repeat("x", 130<<10)
	point := pointReadAddress(id)
	scope := pointReadScope(t, id)
	request := pointReadOpen(SourceModeSnapshot, scope, &point)
	assertControllerCode(t, ValidateSourceOpenRequest(request), "RESOURCE_LIMIT")
	if err := ValidateSourceOpenRequest(pointReadOpen(SourceModeSnapshot, scope, nil)); err != nil {
		t.Fatalf("the scope alone = %v", err)
	}
	small := pointReadAddress("widget-a")
	request = pointReadOpen(SourceModeSnapshot, pointReadScope(t, "widget-a"), &small)
	wire, err := ToProtoSourceOpenRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sourceOpenWireSize(request), proto.Size(wire); got != want {
		t.Fatalf("source open size = %d, want %d", got, want)
	}
}

// A value given twice in a oneOf goes on the wire once, so the open's size
// counts it once: an ID that fits fits however often the scope repeats it.
func TestSourceOpenWireSizeCountsDistinctValues(t *testing.T) {
	id := strings.Repeat("x", 130<<10)
	scope := pointReadScope(t, id)
	twice := []string{id, id}
	scope[1].Values = &twice
	request := pointReadOpen(SourceModeSnapshot, scope, nil)
	if err := ValidateSourceOpenRequest(request); err != nil {
		t.Fatalf("an ID given twice = %v", err)
	}
	values := []string{"b", "a", "b", strings.Repeat("y", 200), "a"}
	scope[1].Values = &values
	request = pointReadOpen(SourceModeSnapshot, scope, nil)
	wire, err := ToProtoSourceOpenRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sourceOpenWireSize(request), proto.Size(wire); got != want {
		t.Fatalf("source open size = %d, want %d", got, want)
	}
}

// A read by ID withdrawn while the point is read delivers nothing: the source
// is reset as its contract changed.
func TestPointReadFencesItsReadByID(t *testing.T) {
	var withdrawn atomic.Bool
	calls := &pointReadCalls{}
	registration := calls.registration(t, func(GetRequest) (Record, error) {
		withdrawn.Store(true)
		return pointReadRecord("widget-a"), nil
	})
	c := pointReadControllerWith(t, func() ResourceType {
		d := pointReadType()
		if withdrawn.Load() {
			d.Capabilities = d.Capabilities[1:]
		}
		return d
	}, registration)
	emitter := &pointEmitter{}
	if err := openPoint(t, c, SourceModeSnapshot, "widget-a", emitter); err != nil {
		t.Fatal(err)
	}
	if len(emitter.observations) != 0 || emitter.reset != SourceResetBindingChanged {
		t.Fatalf("delivered %v, reset %q", emitter.ids(), emitter.reset)
	}
}

func TestPointReadContractHoldsItsReadByID(t *testing.T) {
	point := pointReadAddress("widget-a")
	withdrawn := pointReadType()
	withdrawn.Capabilities = withdrawn.Capabilities[1:]
	for _, mode := range []string{SourceModeSnapshot, SourceModeSnapshotAndUpdates} {
		request := pointReadOpen(mode, pointReadScope(t, "widget-a"), &point)
		if !SourceOperationalContractEqual(pointReadType(), pointReadType(), request) {
			t.Fatalf("%s: an unchanged contract differs", mode)
		}
		if SourceOperationalContractEqual(pointReadType(), withdrawn, request) {
			t.Fatalf("%s: withdrawing get left the contract equal", mode)
		}
	}
	getOnly := pointReadType()
	getOnly.Capabilities = getOnly.Capabilities[:1]
	request := pointReadOpen(SourceModeSnapshot, pointReadScope(t, "widget-a"), &point)
	if !SourceOperationalContractEqual(getOnly, getOnly, request) {
		t.Fatal("a point snapshot needs enumerate")
	}
}

// One ID given twice is one ID, as it is once it crossed the wire.
func TestPointReadNamesOneDistinctID(t *testing.T) {
	scope := pointReadScope(t, "widget-a")
	twice := []string{"widget-a", "widget-a"}
	scope[1].Values = &twice
	target := controllerTarget()
	target.Scope = scope
	if got, ok := PointReadAddress(target, pointReadType()); !ok || !sameAddress(got, pointReadAddress("widget-a")) {
		t.Fatalf("point read address = %+v, %v", got, ok)
	}
	calls := &pointReadCalls{}
	c := pointReadController(t, calls.registration(t, func(GetRequest) (Record, error) {
		return pointReadRecord("widget-a"), nil
	}))
	point := pointReadAddress("widget-a")
	ctx := acceptedControllerContext(context.Background(), t, c)
	if err := c.OpenSource(ctx, pointReadOpen(SourceModeSnapshot, scope, &point), &pointEmitter{}); err != nil {
		t.Fatal(err)
	}
	calls.want(t, 1, 0)
}

func TestPointReadRefusesAPointItsScopeDoesNotName(t *testing.T) {
	collection, err := ScopeForAddress(pointReadAddress("widget-a"), pointReadType())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		scope QueryScope
	}{
		{"another ID", pointReadScope(t, "widget-a")},
		{"the collection", collection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := &pointReadCalls{}
			c := pointReadController(t, calls.registration(t, func(GetRequest) (Record, error) {
				return pointReadRecord("widget-b"), nil
			}))
			point := pointReadAddress("widget-b")
			ctx := acceptedControllerContext(context.Background(), t, c)
			openErr := c.OpenSource(ctx, pointReadOpen(SourceModeSnapshot, tc.scope, &point), &pointEmitter{})
			assertControllerCode(t, openErr, "INVALID_REQUEST")
			calls.want(t, 0, 0)
		})
	}
}

// The host side holds a point read to its open: a begin that does not confirm it,
// in either direction, fails the session before any record, and a record that is
// not the point is refused.
func TestSourceTrackerHoldsThePointRead(t *testing.T) {
	point := pointReadAddress("widget-a")
	mode := SourceModeSnapshotAndUpdates
	pointed := pointReadOpen(mode, pointReadScope(t, "widget-a"), &point)
	collection := pointReadOpen(mode, pointReadScope(t, "widget-a"), nil)
	frame := func(sequence uint64, f SourceFrame) SourceFrame {
		f.SessionID, f.Generation, f.Sequence = "session", "generation", sequence
		return f
	}
	observed := func(id string) []SourceObservation {
		return []SourceObservation{{Record: CompactSourceRecord(pointReadRecord(id))}}
	}

	tracker := NewCatalogBoundSourcePhaseTracker(pointed, pointReadType())
	assertControllerCode(t, tracker.Admit(frame(1, SourceFrame{Begin: &SourceBegin{Mode: mode}})), "UNSUPPORTED")
	tracker = NewCatalogBoundSourcePhaseTracker(collection, pointReadType())
	confirmed := SourceFrame{Begin: &SourceBegin{Mode: mode, Point: true}}
	assertControllerCode(t, tracker.Admit(frame(1, confirmed)), "PROVIDER_ERROR")

	tracker = NewCatalogBoundSourcePhaseTracker(pointed, pointReadType())
	if err := tracker.Admit(frame(1, confirmed)); err != nil {
		t.Fatal(err)
	}
	neighbour := SourceFrame{Snapshot: &SourceSnapshot{Observations: observed("widget-b")}}
	assertControllerCode(t, tracker.Admit(frame(2, neighbour)), "PROVIDER_ERROR")
	own := SourceFrame{Snapshot: &SourceSnapshot{Observations: observed("widget-a")}}
	if err := tracker.Admit(frame(2, own)); err != nil {
		t.Fatal(err)
	}
	coverage := SourceCoverage{
		Enumeration: EnumerationExhausted, Consistency: ConsistencyBestEffort, Limitations: []string{},
	}
	end := SourceFrame{SnapshotEnd: &SourceSnapshotEnd{Coverage: coverage, Continuity: ContinuityBestEffort}}
	if err := tracker.Admit(frame(3, end)); err != nil {
		t.Fatal(err)
	}
	removal := SourceFrame{Changes: &SourceChanges{Changes: []SourceChange{pointRemove("widget-b")}}}
	assertControllerCode(t, tracker.Admit(frame(4, removal)), "PROVIDER_ERROR")
}

func TestSelectsIDSurvivesTheWire(t *testing.T) {
	catalog := Catalog{
		Provider: "test", Revision: "catalog-1", Coverage: Coverage{Kind: "complete", Paths: []string{}},
		Types: []ResourceType{pointReadType()},
	}
	encoded, err := ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := FromProtoCatalog(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Types[0].QueryDimensions, catalog.Types[0].QueryDimensions) {
		t.Fatalf("query dimensions = %+v", decoded.Types[0].QueryDimensions)
	}
}
