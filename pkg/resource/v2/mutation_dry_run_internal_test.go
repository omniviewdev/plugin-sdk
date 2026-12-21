package resourcev2

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"
)

// dryRunProbe records what the two handlers of a registration were asked: writes are the calls of Mutate, and
// dryRuns those of MutateDryRun. A Mutate that is ever handed a dry run sets sawDryInMutate.
type dryRunProbe struct {
	writes         atomic.Int32
	dryRuns        atomic.Int32
	sawDryInMutate atomic.Bool
	answer         Record
}

// dryRunConfig serves "opaque/type" with the capabilities given and both handlers, which report to probe.
func dryRunConfig(probe *dryRunProbe, capabilities ...Capability) Config[string] {
	cfg := controllerConfig()
	base := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, request CatalogRequest) (Catalog, error) {
		catalog, err := base(ctx, request)
		catalog.Types[0].Capabilities = capabilities
		return catalog, err
	}
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type",
		Mutate: func(_ context.Context, _ *string, request MutationRequest) (Record, error) {
			probe.writes.Add(1)
			if request.DryRun {
				probe.sawDryInMutate.Store(true)
			}
			return probe.answer, nil
		},
		MutateDryRun: func(_ context.Context, _ *string, request MutationRequest) (Record, error) {
			probe.dryRuns.Add(1)
			if !request.DryRun {
				probe.sawDryInMutate.Store(true) // The lane is only for dry runs.
			}
			return probe.answer, nil
		},
	}}
	return cfg
}

// requireNoCalls fails if either handler ran, or if Mutate was ever handed a dry run.
func (p *dryRunProbe) requireNoCalls(t *testing.T, what string) {
	t.Helper()
	if p.writes.Load() != 0 || p.dryRuns.Load() != 0 || p.sawDryInMutate.Load() {
		t.Fatalf("%s reached the provider: %d writes, %d dry runs", what, p.writes.Load(), p.dryRuns.Load())
	}
}

func dryRunRequest(verb string, dryRun bool) MutationRequest {
	return MutationRequest{
		Route:     controllerTarget().Route,
		Reference: controllerRecord().Reference,
		Operation: verb,
		Input:     Value{Kind: "map", Map: map[string]Value{}},
		DryRun:    dryRun,
	}
}

// A dry run for a capability that does not declare it never reaches the provider's Mutate: an old
// provider would perform the write.
func TestMutationDryRunIsRefusedBeforeTheProviderWithoutTheCapabilityFlag(t *testing.T) {
	probe := &dryRunProbe{answer: controllerRecord()}
	c := newTestController(t, dryRunConfig(probe,
		Capability{Operation: OperationCreate, Scope: QueryScope{}, DryRun: true},
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}},
	))
	ctx := acceptedControllerContext(context.Background(), t, c)

	request := dryRunRequest("update", true)
	_, err := AdmitOperation(ctx, c, request)
	assertControllerCode(t, err, "UNSUPPORTED")
	_, err = c.MutateDryRun(ctx, request)
	assertControllerCode(t, err, "UNSUPPORTED")
	probe.requireNoCalls(t, "a dry run of a capability that does not declare it")
	if _, err = c.Mutate(ctx, dryRunRequest("update", false)); err != nil || probe.writes.Load() != 1 {
		t.Fatalf("the update itself stopped working: %v, %d calls", err, probe.writes.Load())
	}
}

func TestMutationDryRunReachesTheProviderWithTheFlagAndItsAnswerIsReturnedUnchanged(t *testing.T) {
	answer := controllerRecord()
	answer.Body = Value{Kind: "map", Map: map[string]Value{"replicas": {Kind: "int64", Int: "3"}}}
	probe := &dryRunProbe{answer: answer}
	c := newTestController(t, dryRunConfig(probe,
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true},
	))
	ctx := acceptedControllerContext(context.Background(), t, c)

	got, err := c.MutateDryRun(ctx, dryRunRequest("update", true))
	if err != nil {
		t.Fatal(err)
	}
	if probe.dryRuns.Load() != 1 || probe.writes.Load() != 0 || probe.sawDryInMutate.Load() {
		t.Fatalf("%d dry runs and %d writes reached the provider", probe.dryRuns.Load(), probe.writes.Load())
	}
	if got.Body.Map["replicas"].Int != "3" {
		t.Fatalf("the provider's answer changed on the way out: %+v", got.Body)
	}

	if _, err = c.Mutate(ctx, dryRunRequest("update", false)); err != nil {
		t.Fatal(err)
	}
	if probe.dryRuns.Load() != 1 || probe.writes.Load() != 1 || probe.sawDryInMutate.Load() {
		t.Fatal("an ordinary update did not go to Mutate alone")
	}
	// The lane is for dry runs only: it takes no ordinary update.
	_, err = c.MutateDryRun(ctx, dryRunRequest("update", false))
	assertControllerCode(t, err, "INVALID_REQUEST")
	if probe.dryRuns.Load() != 1 || probe.writes.Load() != 1 {
		t.Fatal("an ordinary update reached the dry run lane")
	}
}

// Mutate handles real writes only. Whatever a catalog declares, a request with DryRun set never reaches the
// provider's Mutate: a forgotten branch there would be a real write that the person was told was a preview.
func TestMutateNeverReceivesADryRun(t *testing.T) {
	probe := &dryRunProbe{answer: controllerRecord()}
	c := newTestController(t, dryRunConfig(probe,
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true},
	))
	ctx := acceptedControllerContext(context.Background(), t, c)
	_, err := c.Mutate(ctx, dryRunRequest("update", true))
	assertControllerCode(t, err, "INVALID_REQUEST")
	probe.requireNoCalls(t, "a dry run sent to Mutate")
}

// A provider that implements Mutate and no dry run handler is never handed a dry run, even when its catalog wrongly
// claims support: the catalog is refused, and a request for the dry run is refused before any handler.
func TestAProviderWithoutADryRunHandlerCannotDeclareOne(t *testing.T) {
	probe := &dryRunProbe{answer: controllerRecord()}
	cfg := dryRunConfig(probe, Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true})
	cfg.Registrations[0].MutateDryRun = nil
	c := newTestController(t, cfg)
	ctx := context.Background()
	_, err := c.Catalog(ctx, CatalogRequest{Route: controllerTarget().Route})
	assertControllerCode(t, err, "INVALID_REQUEST")
	_, err = c.MutateDryRun(WithCatalogRevision(ctx, "catalog-1"), dryRunRequest("update", true))
	if ErrorCode(err) == "" {
		t.Fatalf("a dry run was served without a handler: %v", err)
	}
	probe.requireNoCalls(t, "a dry run for a registration without a dry run handler")

	// The same holds for a provider that implements Mutator and not DryRunMutator, which lists the trait itself.
	direct := mutatorOnly{probe: probe, catalog: dryRunCatalog(Capability{
		Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true,
	})}
	catalog, err := direct.Catalog(ctx, CatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateProviderCatalog(ctx, direct, catalog); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a Mutator without DryRunMutator declared a dry run: %v", err)
	}
	probe.requireNoCalls(t, "a catalog check")
}

// mutatorOnly is a direct provider that implements Mutator alone and states the trait in its own list.
type mutatorOnly struct {
	probe   *dryRunProbe
	catalog Catalog
}

func (m mutatorOnly) Catalog(context.Context, CatalogRequest) (Catalog, error) { return m.catalog, nil }

func (m mutatorOnly) Features(context.Context) (FeatureSet, error) {
	return FeatureSet{Traits: []Feature{FeatureMutationDryRun}}, nil
}

func (m mutatorOnly) Mutate(context.Context, MutationRequest) (Record, error) {
	m.probe.writes.Add(1)
	return Record{}, nil
}

func TestMutationDryRunIsInvalidForDeleteAndForAVerbNoCapabilityNames(t *testing.T) {
	if err := ValidateMutationRequest(dryRunRequest("delete", true)); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("dry run of delete: %v", err)
	}
	for _, verb := range []string{"create", "update"} {
		if err := ValidateMutationRequest(dryRunRequest(verb, true)); err != nil {
			t.Fatalf("dry run of %s: %v", verb, err)
		}
	}

	probe := &dryRunProbe{answer: controllerRecord()}
	c := newTestController(t, dryRunConfig(probe,
		Capability{Operation: OperationDelete, Scope: QueryScope{}},
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true},
	))
	ctx := acceptedControllerContext(context.Background(), t, c)
	_, err := c.MutateDryRun(ctx, dryRunRequest("delete", true))
	assertControllerCode(t, err, "INVALID_REQUEST")
	probe.requireNoCalls(t, "a dry run of delete")
}

func dryRunCatalog(capability Capability) Catalog {
	return Catalog{
		Provider: "test", Revision: "catalog-1", Coverage: Coverage{Kind: "complete", Paths: []string{}},
		Types: []ResourceType{{
			Type:               "opaque/type",
			IdentityDimensions: []Dimension{},
			QueryDimensions:    []Dimension{},
			Representations:    []Representation{controllerRepresentation()},
			Capabilities:       []Capability{capability},
		}},
	}
}

func TestOnlyCreateAndUpdateCapabilitiesMayDeclareDryRun(t *testing.T) {
	granted := FeatureSet{Traits: []Feature{FeatureMutationDryRun}}
	for _, operation := range []Operation{
		OperationGet, OperationEnumerate, OperationNativeQuery, OperationCreate, OperationMutationUpdate,
		OperationDelete, OperationAction, OperationSourceUpdates,
	} {
		accepted := operation == OperationCreate || operation == OperationMutationUpdate
		capability := Capability{Operation: operation, Scope: QueryScope{}, DryRun: true}
		if operation == OperationSourceUpdates {
			capability.Guarantee = ContinuityBestEffort
		}
		err := ValidateCatalogFeatures(dryRunCatalog(capability), granted)
		if accepted && err != nil {
			t.Errorf("%s capability with a dry run refused: %v", operation, err)
		}
		if !accepted && ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s capability with a dry run: %v, want INVALID_REQUEST", operation, err)
		}
		if _, wireErr := ToProtoCatalog(dryRunCatalog(capability)); accepted != (wireErr == nil) {
			t.Errorf("%s capability with a dry run on the wire: %v", operation, wireErr)
		}
	}
}

func TestACatalogThatDeclaresDryRunNeedsTheTrait(t *testing.T) {
	catalog := dryRunCatalog(Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true})
	if err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureMutationDryRun}}); err != nil {
		t.Fatalf("ValidateFeatures refuses the trait: %v", err)
	}
	if string(FeatureMutationDryRun) != "mutationDryRun" {
		t.Fatalf("the trait is named %q", FeatureMutationDryRun)
	}
	if err := ValidateCatalogFeatures(catalog, FeatureSet{Traits: []Feature{}}); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a catalog with a dry run and no trait: %v", err)
	}
	if err := ValidateCatalogFeatures(catalog, FeatureSet{Traits: []Feature{FeatureMutationDryRun}}); err != nil {
		t.Fatalf("a catalog with a dry run and the trait: %v", err)
	}
	catalog.Types[0].Capabilities[0].DryRun = false
	if err := ValidateCatalogFeatures(catalog, FeatureSet{Traits: []Feature{}}); err != nil {
		t.Fatalf("a catalog with no dry run needs no trait: %v", err)
	}
}

// negotiating is a provider that states the traits it was given, as a plugin that lists its own traits does.
type negotiating struct {
	*Controller[string]
	traits []Feature
}

func (n negotiating) Features(context.Context) (FeatureSet, error) {
	return FeatureSet{Traits: n.traits}, nil
}

// A plugin that declares the flag and does not state the trait fails registration: its catalog is refused
// where a provider is asked for it, never served.
func TestAPluginThatDeclaresDryRunWithoutStatingTheTraitFailsRegistration(t *testing.T) {
	probe := &dryRunProbe{answer: controllerRecord()}
	c := newTestController(t, dryRunConfig(probe,
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true},
	))
	ctx := context.Background()
	catalog, err := c.Catalog(ctx, CatalogRequest{Route: controllerTarget().Route})
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateProviderCatalog(ctx, c, catalog); err != nil {
		t.Fatalf("the controller states the trait itself: %v", err)
	}
	silent := negotiating{Controller: c, traits: []Feature{}}
	if err = ValidateProviderCatalog(ctx, silent, catalog); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a provider that does not state the trait was accepted: %v", err)
	}
	stating := negotiating{Controller: c, traits: []Feature{FeatureMutationDryRun}}
	if err = ValidateProviderCatalog(ctx, stating, catalog); err != nil {
		t.Fatalf("a provider that states the trait was refused: %v", err)
	}
}

func TestMutationDryRunTraitIsStatedOnlyByAProviderThatMutates(t *testing.T) {
	probe := &dryRunProbe{answer: controllerRecord()}
	mutating := newTestController(t, dryRunConfig(probe, Capability{Operation: OperationCreate, Scope: QueryScope{}}))
	features, err := mutating.Features(context.Background())
	if err != nil || !features.Has(FeatureMutationDryRun) {
		t.Fatalf("a controller with a MutateDryRun handler: %v, %v", features, err)
	}
	writing := dryRunConfig(probe, Capability{Operation: OperationCreate, Scope: QueryScope{}})
	writing.Registrations[0].MutateDryRun = nil
	features, err = newTestController(t, writing).Features(context.Background())
	if err != nil || features.Has(FeatureMutationDryRun) {
		t.Fatalf("a controller with a Mutate handler alone states the trait: %v, %v", features, err)
	}
	reading := controllerConfig()
	reading.Registrations = []Registration[string]{{
		Type: "opaque/type",
		Get: func(context.Context, *string, GetRequest) (Record, error) {
			return controllerRecord(), nil
		},
	}}
	features, err = newTestController(t, reading).Features(context.Background())
	if err != nil || features.Has(FeatureMutationDryRun) {
		t.Fatalf("a controller that cannot mutate states the trait: %v, %v", features, err)
	}
	// A provider that lists the trait without implementing DryRunMutator has it withdrawn.
	for name, provider := range map[string]Provider{
		"no Mutator": onlyNegotiating{traits: []Feature{FeatureMutationDryRun}},
		"a Mutator and no dry runs": mutatorOnly{
			probe: probe, catalog: dryRunCatalog(Capability{Operation: OperationCreate, Scope: QueryScope{}}),
		},
	} {
		detected, detectErr := DetectFeatures(context.Background(), provider)
		if detectErr != nil {
			t.Fatal(detectErr)
		}
		if detected.Has(FeatureMutationDryRun) {
			t.Fatalf("the trait stood for a provider with %s", name)
		}
	}
}

// onlyNegotiating is a provider with no Mutate method that lists the trait anyway.
type onlyNegotiating struct {
	Provider
	traits []Feature
}

func (n onlyNegotiating) Features(context.Context) (FeatureSet, error) {
	return FeatureSet{Traits: n.traits}, nil
}

func dryRunWireRequest() MutationRequest {
	revision := "rev-7"
	return MutationRequest{
		Route: AccessRoute{Connection: "explicit"},
		Reference: ResourceReference{Address: ResourceAddress{
			Provider: "test", Authority: "authority", Type: "widgets", ID: "w1",
			Scope: []ScopeEntry{{Dimension: "team", Value: "blue"}},
		}},
		Operation:        "update",
		Input:            Value{Kind: "map", Map: map[string]Value{"name": {Kind: "string", String: "w1"}}},
		ExpectedRevision: &revision,
	}
}

func marshalDeterministic(t *testing.T, message proto.Message) string {
	t.Helper()
	out, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(out)
}

// The bytes a request and a catalog had before the dry run existed: a request and a catalog that use none of it
// are unchanged on the wire, so an older peer reads them as it always did.
func TestMutationWireWithoutDryRunKeepsItsBytes(t *testing.T) {
	const request = "0a0a0a086578706c69636974122e0a2c0a04746573741209617574686f726974791a0777696467657473" +
		"220c0a047465616d1204626c75652a0277311a0675706461746522104a0e0a0c0a046e616d6512041a0277312a057265762d37"
	p, err := ToProtoMutationRequest(dryRunWireRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := marshalDeterministic(t, p); got != request {
		t.Fatalf("a request without DryRun changed on the wire:\n got %s\nwant %s", got, request)
	}
	encoded, err := json.Marshal(dryRunWireRequest())
	if err != nil || strings.Contains(string(encoded), "dryRun") {
		t.Fatalf("a request without DryRun spells it in JSON: %s, %v", encoded, err)
	}

	const catalog = "0a0474657374126c0a07776964676574731207576964676574731a060a047465616d22060a047465616d2a0e0a08" +
		"646f63756d656e741202723132220a0e6d75746174696f6e55706461746512100a0e0a047465616d1a060a04626c756532140a0663" +
		"7265617465120a0a080a047465616d12001a0263312a0a0a08636f6d706c657465"
	values := []string{"blue"}
	c := Catalog{Provider: "test", Revision: "c1", Coverage: Coverage{Kind: "complete"}, Types: []ResourceType{{
		Type: "widgets", DisplayName: "Widgets",
		IdentityDimensions: []Dimension{{Name: "team"}}, QueryDimensions: []Dimension{{Name: "team"}},
		Representations: []Representation{{ID: "document", Revision: "r1"}},
		Capabilities: []Capability{
			{Operation: OperationMutationUpdate, Scope: QueryScope{{Dimension: "team", Match: ScopeOneOf, Values: &values}}},
			{Operation: OperationCreate, Scope: QueryScope{{Dimension: "team", Match: ScopeAny}}},
		},
	}}}
	cp, err := ToProtoCatalog(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := marshalDeterministic(t, cp); got != catalog {
		t.Fatalf("a catalog without the flag changed on the wire:\n got %s\nwant %s", got, catalog)
	}
}

func TestMutationDryRunSurvivesTheWireAndJSON(t *testing.T) {
	request := dryRunWireRequest()
	request.DryRun = true
	adapterRoundTrip(t, request, ToProtoMutationRequest, FromProtoMutationRequest)
	p, err := ToProtoMutationRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if !p.GetDryRun() {
		t.Fatal("DryRun was not encoded")
	}
	back, err := FromProtoMutationRequest(p)
	if err != nil || !back.DryRun {
		t.Fatalf("DryRun was not decoded: %+v, %v", back, err)
	}
	encoded, err := json.Marshal(request)
	if err != nil || !strings.Contains(string(encoded), `"dryRun":true`) {
		t.Fatalf("JSON: %s, %v", encoded, err)
	}
	var decoded MutationRequest
	if err = json.Unmarshal(encoded, &decoded); err != nil || !decoded.DryRun {
		t.Fatalf("decoded: %+v, %v", decoded, err)
	}
	duplicate := strings.Replace(string(encoded), `"dryRun":true`, `"dryRun":true,"dryRun":false`, 1)
	if err = json.Unmarshal([]byte(duplicate), &decoded); err == nil {
		t.Fatal("a duplicate dryRun member was accepted")
	}

	capability := Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true}
	catalog := dryRunCatalog(capability)
	adapterRoundTrip(t, catalog, ToProtoCatalog, FromProtoCatalog)
	cp, err := ToProtoCatalog(catalog)
	if err != nil || !cp.GetTypes()[0].GetCapabilities()[0].GetDryRun() {
		t.Fatalf("the capability flag was not encoded: %v", err)
	}
}

// A verb no capability names is never a dry run: it is refused before the provider like any unknown verb.
func TestMutationDryRunOfAnUnknownVerbIsRefusedBeforeTheProvider(t *testing.T) {
	probe := &dryRunProbe{answer: controllerRecord()}
	c := newTestController(t, dryRunConfig(probe,
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true},
	))
	ctx := acceptedControllerContext(context.Background(), t, c)
	for _, verb := range []string{"replace", "patch", "Update", ""} {
		_, err := c.MutateDryRun(ctx, dryRunRequest(verb, true))
		if ErrorCode(err) != "UNSUPPORTED" && ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("a dry run of %q: %v", verb, err)
		}
	}
	probe.requireNoCalls(t, "a dry run of an unknown verb")
}

// A dry run is admitted only where a capability declares it. A narrow capability that does declare it, beside a
// broader one that does not, never widens the dry run to the broader scope.
func TestADryRunIsNeverAdmittedOutsideTheNarrowScopeThatDeclaresIt(t *testing.T) {
	regions := func(values ...string) QueryScope {
		return QueryScope{{Dimension: "region", Match: ScopeOneOf, Values: &values}}
	}
	var calls, dryCalls atomic.Int32
	answer := func(request MutationRequest) Record {
		return Record{
			Reference: request.Reference, Body: Value{Kind: "map", Map: map[string]Value{}},
			Representation: controllerRepresentation(), Coverage: Coverage{Kind: "complete", Paths: []string{}},
		}
	}
	cfg := controllerConfig()
	cfg.Catalog = func(context.Context, CatalogRequest) (Catalog, error) {
		return Catalog{
			Provider: "test", Revision: "catalog-1", Coverage: Coverage{Kind: "complete", Paths: []string{}},
			Types: []ResourceType{{
				Type:               "opaque/type",
				IdentityDimensions: []Dimension{{Name: "region"}},
				QueryDimensions:    []Dimension{{Name: "region"}},
				Representations:    []Representation{controllerRepresentation()},
				Capabilities: []Capability{
					{Operation: OperationMutationUpdate, Scope: QueryScope{{Dimension: "region", Match: ScopeAny}}},
					{Operation: OperationMutationUpdate, Scope: regions("a"), DryRun: true},
				},
			}},
		}, nil
	}
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type",
		Mutate: func(_ context.Context, _ *string, request MutationRequest) (Record, error) {
			calls.Add(1)
			return answer(request), nil
		},
		MutateDryRun: func(_ context.Context, _ *string, request MutationRequest) (Record, error) {
			dryCalls.Add(1)
			return answer(request), nil
		},
	}}
	c := newTestController(t, cfg)
	ctx := acceptedControllerContext(context.Background(), t, c)
	in := func(region string, dryRun bool) MutationRequest {
		address := controllerAddress()
		address.Scope = []ScopeEntry{{Dimension: "region", Value: region}}
		request := dryRunRequest("update", dryRun)
		request.Reference = ResourceReference{Address: address}
		return request
	}

	for _, region := range []string{"b", "ab", ""} {
		request := in(region, true)
		if region == "" {
			request.Reference.Address.Scope = []ScopeEntry{{Dimension: "region", Value: "A"}}
		}
		if _, err := AdmitOperation(ctx, c, request); ErrorCode(err) != "UNSUPPORTED" && ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("admission of a dry run in region %q: %v", region, err)
		}
		if _, err := c.MutateDryRun(ctx, request); ErrorCode(err) != "UNSUPPORTED" && ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("a dry run in region %q: %v", region, err)
		}
	}
	if calls.Load() != 0 || dryCalls.Load() != 0 {
		t.Fatalf("a dry run outside the narrow scope reached the provider: %d writes, %d dry runs",
			calls.Load(), dryCalls.Load())
	}
	if _, err := c.Mutate(ctx, in("b", false)); err != nil || calls.Load() != 1 || dryCalls.Load() != 0 {
		t.Fatalf("the ordinary write of the broader scope: %v, %d calls, %d dry", err, calls.Load(), dryCalls.Load())
	}
	if _, err := c.MutateDryRun(ctx, in("a", true)); err != nil || calls.Load() != 1 || dryCalls.Load() != 1 {
		t.Fatalf("the dry run of the narrow scope: %v, %d calls, %d dry", err, calls.Load(), dryCalls.Load())
	}
}
