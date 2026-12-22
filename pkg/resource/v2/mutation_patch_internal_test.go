package resourcev2

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// patchProbe records what the three handlers of a registration were asked. A Mutate that is ever handed a patch, a
// MutatePatch that is ever handed a request without one or with a dry run, and a MutateDryRun that is ever handed a
// request without a dry run, set wrongLane.
type patchProbe struct {
	writes    atomic.Int32
	patches   atomic.Int32
	dryRuns   atomic.Int32
	wrongLane atomic.Bool
	answer    Record
	seen      atomic.Pointer[MutationRequest]
}

func patchConfig(probe *patchProbe, capabilities ...Capability) Config[string] {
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
			if request.DryRun || request.Patch != nil {
				probe.wrongLane.Store(true)
			}
			return probe.answer, nil
		},
		MutateDryRun: func(_ context.Context, _ *string, request MutationRequest) (Record, error) {
			probe.dryRuns.Add(1)
			probe.seen.Store(&request)
			if !request.DryRun {
				probe.wrongLane.Store(true)
			}
			return probe.answer, nil
		},
		MutatePatch: func(_ context.Context, _ *string, request MutationRequest) (Record, error) {
			probe.patches.Add(1)
			probe.seen.Store(&request)
			if request.DryRun || len(request.Patch) == 0 {
				probe.wrongLane.Store(true)
			}
			return probe.answer, nil
		},
	}}
	return cfg
}

func (p *patchProbe) requireNoCalls(t *testing.T, what string) {
	t.Helper()
	if p.writes.Load() != 0 || p.patches.Load() != 0 || p.dryRuns.Load() != 0 || p.wrongLane.Load() {
		t.Fatalf("%s reached the provider: %d writes, %d patches, %d dry runs",
			what, p.writes.Load(), p.patches.Load(), p.dryRuns.Load())
	}
}

func patchInt(n string) *Value { return &Value{Kind: "int64", Int: n} }

func patchString(s string) *Value { return &Value{Kind: "string", String: s} }

// patchRequest is an update of one field, from the value the person saw to a new one.
func patchRequest(dryRun bool) MutationRequest {
	request := dryRunRequest("update", dryRun)
	request.Input = Value{}
	request.Patch = []FieldChange{{Path: FieldPath{"spec", "replicas"}, Value: patchInt("3"), Expected: patchInt("2")}}
	return request
}

func patchCapability(dryRun bool) Capability {
	return Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, Patch: true, DryRun: dryRun}
}

// A patch for a capability that does not declare it never reaches the provider: an old provider would read an
// update with no input as a write of nothing.
func TestAPatchIsRefusedBeforeTheProviderWithoutTheCapabilityFlag(t *testing.T) {
	probe := &patchProbe{answer: controllerRecord()}
	c := newTestController(t, patchConfig(probe,
		Capability{Operation: OperationCreate, Scope: QueryScope{}, DryRun: true},
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true},
	))
	ctx := acceptedControllerContext(context.Background(), t, c)

	_, err := AdmitOperation(ctx, c, patchRequest(false))
	assertControllerCode(t, err, "UNSUPPORTED")
	_, err = c.MutatePatch(ctx, patchRequest(false))
	assertControllerCode(t, err, "UNSUPPORTED")
	_, err = c.MutateDryRun(ctx, patchRequest(true))
	assertControllerCode(t, err, "UNSUPPORTED")
	probe.requireNoCalls(t, "a patch of a capability that does not declare it")
	if _, err = c.Mutate(ctx, dryRunRequest("update", false)); err != nil || probe.writes.Load() != 1 {
		t.Fatalf("the update itself stopped working: %v, %d calls", err, probe.writes.Load())
	}
}

func TestAPatchReachesMutatePatchAloneAndItsAnswerIsReturnedUnchanged(t *testing.T) {
	answer := controllerRecord()
	answer.Body = Value{Kind: "map", Map: map[string]Value{"replicas": {Kind: "int64", Int: "3"}}}
	probe := &patchProbe{answer: answer}
	c := newTestController(t, patchConfig(probe, patchCapability(false)))
	ctx := acceptedControllerContext(context.Background(), t, c)

	got, err := c.MutatePatch(ctx, patchRequest(false))
	if err != nil {
		t.Fatal(err)
	}
	if probe.patches.Load() != 1 || probe.writes.Load() != 0 || probe.dryRuns.Load() != 0 || probe.wrongLane.Load() {
		t.Fatalf("%d patches, %d writes and %d dry runs reached the provider",
			probe.patches.Load(), probe.writes.Load(), probe.dryRuns.Load())
	}
	if got.Body.Map["replicas"].Int != "3" {
		t.Fatalf("the provider's answer changed on the way out: %+v", got.Body)
	}
	seen := probe.seen.Load()
	if len(seen.Patch) != 1 || seen.Patch[0].Expected == nil || seen.Patch[0].Expected.Int != "2" ||
		!zeroValue(seen.Input) {
		t.Fatalf("the provider saw %+v", seen)
	}

	// Each lane takes its own request and nothing else.
	_, err = c.Mutate(ctx, patchRequest(false))
	assertControllerCode(t, err, "INVALID_REQUEST")
	_, err = c.MutatePatch(ctx, dryRunRequest("update", false))
	assertControllerCode(t, err, "INVALID_REQUEST")
	_, err = c.MutatePatch(ctx, patchRequest(true))
	assertControllerCode(t, err, "INVALID_REQUEST")
	if probe.patches.Load() != 1 || probe.writes.Load() != 0 || probe.wrongLane.Load() {
		t.Fatal("a request reached the wrong lane")
	}
	if _, err = c.Mutate(ctx, dryRunRequest("update", false)); err != nil || probe.writes.Load() != 1 {
		t.Fatalf("a whole-object update: %v, %d writes", err, probe.writes.Load())
	}
	if probe.patches.Load() != 1 || probe.wrongLane.Load() {
		t.Fatal("a whole-object update reached the patch lane")
	}
}

// A dry run of a patch is a dry run: it goes to MutateDryRun and writes nothing, and it needs one capability that
// declares both flags. Two capabilities that declare one each do not make it.
func TestADryRunOfAPatchNeedsACapabilityThatDeclaresBoth(t *testing.T) {
	probe := &patchProbe{answer: controllerRecord()}
	c := newTestController(t, patchConfig(probe, patchCapability(true)))
	ctx := acceptedControllerContext(context.Background(), t, c)
	if _, err := c.MutateDryRun(ctx, patchRequest(true)); err != nil {
		t.Fatal(err)
	}
	if probe.dryRuns.Load() != 1 || probe.patches.Load() != 0 || probe.writes.Load() != 0 || probe.wrongLane.Load() {
		t.Fatalf("%d dry runs, %d patches, %d writes", probe.dryRuns.Load(), probe.patches.Load(), probe.writes.Load())
	}
	if seen := probe.seen.Load(); !seen.DryRun || len(seen.Patch) != 1 {
		t.Fatalf("the dry run lane saw %+v", seen)
	}

	dryRunOnly := Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true}
	for name, capabilities := range map[string][]Capability{
		"a dry run flag alone":    {dryRunOnly},
		"a patch flag alone":      {patchCapability(false)},
		"one flag on each of two": {dryRunOnly, patchCapability(false)},
	} {
		refusing := &patchProbe{answer: controllerRecord()}
		other := newTestController(t, patchConfig(refusing, capabilities...))
		_, err := other.MutateDryRun(acceptedControllerContext(context.Background(), t, other), patchRequest(true))
		assertControllerCode(t, err, "UNSUPPORTED")
		refusing.requireNoCalls(t, "a dry run of a patch with "+name)
	}
}

// A provider that has no patch handler never has a patch routed to it, and cannot declare the flag.
func TestAProviderWithoutAPatchHandlerCannotDeclareOne(t *testing.T) {
	probe := &patchProbe{answer: controllerRecord()}
	cfg := patchConfig(probe, patchCapability(false))
	cfg.Registrations[0].MutatePatch = nil
	c := newTestController(t, cfg)
	_, err := c.Catalog(context.Background(), CatalogRequest{Route: controllerTarget().Route})
	assertControllerCode(t, err, "INVALID_REQUEST")
	_, err = c.MutatePatch(WithCatalogRevision(context.Background(), "catalog-1"), patchRequest(false))
	if ErrorCode(err) == "" {
		t.Fatalf("a patch was served without a handler: %v", err)
	}
	probe.requireNoCalls(t, "a patch for a registration without a patch handler")

	direct := mutatorOnly{probe: &dryRunProbe{}, catalog: dryRunCatalog(patchCapability(false))}
	catalog, err := direct.Catalog(context.Background(), CatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateProviderCatalog(context.Background(), direct, catalog); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a Mutator without PatchMutator declared a patch: %v", err)
	}
}

func TestOnlyAnUpdateCapabilityMayDeclareAPatch(t *testing.T) {
	granted := FeatureSet{Traits: []Feature{FeatureMutationPatch}}
	for _, operation := range []Operation{
		OperationGet, OperationEnumerate, OperationNativeQuery, OperationCreate, OperationMutationUpdate,
		OperationDelete, OperationAction, OperationSourceUpdates,
	} {
		accepted := operation == OperationMutationUpdate
		capability := Capability{Operation: operation, Scope: QueryScope{}, Patch: true}
		if operation == OperationSourceUpdates {
			capability.Guarantee = ContinuityBestEffort
		}
		err := ValidateCatalogFeatures(dryRunCatalog(capability), granted)
		if accepted && err != nil {
			t.Errorf("%s capability with a patch refused: %v", operation, err)
		}
		if !accepted && ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s capability with a patch: %v, want INVALID_REQUEST", operation, err)
		}
		if _, wireErr := ToProtoCatalog(dryRunCatalog(capability)); accepted != (wireErr == nil) {
			t.Errorf("%s capability with a patch on the wire: %v", operation, wireErr)
		}
	}
}

func TestACatalogThatDeclaresAPatchNeedsTheTrait(t *testing.T) {
	catalog := dryRunCatalog(patchCapability(false))
	if string(FeatureMutationPatch) != "mutationPatch" {
		t.Fatalf("the trait is named %q", FeatureMutationPatch)
	}
	for name, traits := range map[string][]Feature{
		"no trait":                     {},
		"the dry run trait, not patch": {FeatureMutationDryRun},
	} {
		if err := ValidateCatalogFeatures(catalog, FeatureSet{Traits: traits}); ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("a catalog with a patch and %s: %v", name, err)
		}
	}
	if err := ValidateCatalogFeatures(catalog, FeatureSet{Traits: []Feature{FeatureMutationPatch}}); err != nil {
		t.Fatalf("a catalog with a patch and the trait: %v", err)
	}
	catalog.Types[0].Capabilities[0].Patch = false
	if err := ValidateCatalogFeatures(catalog, FeatureSet{Traits: []Feature{}}); err != nil {
		t.Fatalf("a catalog with no patch needs no trait: %v", err)
	}

	probe := &patchProbe{answer: controllerRecord()}
	c := newTestController(t, patchConfig(probe, patchCapability(false)))
	ctx := context.Background()
	declared, err := c.Catalog(ctx, CatalogRequest{Route: controllerTarget().Route})
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateProviderCatalog(ctx, c, declared); err != nil {
		t.Fatalf("the controller states the trait itself: %v", err)
	}
	silent := negotiating{Controller: c, traits: []Feature{}}
	if err = ValidateProviderCatalog(ctx, silent, declared); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a provider that does not state the trait was accepted: %v", err)
	}
}

// patchListing is a provider that implements Mutator alone and lists the patch trait in its own list.
type patchListing struct{ mutatorOnly }

func (patchListing) Features(context.Context) (FeatureSet, error) {
	return FeatureSet{Traits: []Feature{FeatureMutationPatch}}, nil
}

func TestThePatchTraitIsStatedOnlyByAProviderThatPatches(t *testing.T) {
	probe := &patchProbe{answer: controllerRecord()}
	features, err := newTestController(t, patchConfig(probe, patchCapability(false))).Features(context.Background())
	if err != nil || !features.Has(FeatureMutationPatch) {
		t.Fatalf("a controller with a MutatePatch handler: %v, %v", features, err)
	}
	cfg := patchConfig(probe, patchCapability(false))
	cfg.Registrations[0].MutatePatch = nil
	features, err = newTestController(t, cfg).Features(context.Background())
	if err != nil || features.Has(FeatureMutationPatch) {
		t.Fatalf("a controller with no patch handler states the trait: %v, %v", features, err)
	}
	// A provider that lists the trait without implementing PatchMutator has it withdrawn.
	for name, provider := range map[string]Provider{
		"no Mutator": onlyNegotiating{traits: []Feature{FeatureMutationPatch}},
		"a Mutator and no patching": patchListing{mutatorOnly{
			probe: &dryRunProbe{}, catalog: dryRunCatalog(patchCapability(false)),
		}},
	} {
		detected, detectErr := DetectFeatures(context.Background(), provider)
		if detectErr != nil {
			t.Fatal(detectErr)
		}
		if detected.Has(FeatureMutationPatch) {
			t.Fatalf("the trait stood for a provider with %s", name)
		}
	}
}

// patchCase is one request that ValidateMutationRequest is asked about: the patch request of patchRequest, changed.
type patchCase struct {
	name   string
	mutate func(*MutationRequest)
	want   string
}

func withChanges(changes ...FieldChange) func(*MutationRequest) {
	return func(r *MutationRequest) { r.Patch = changes }
}

func withPath(segments ...string) func(*MutationRequest) {
	return func(r *MutationRequest) { r.Patch[0].Path = segments }
}

func withChange(change func(*FieldChange)) func(*MutationRequest) {
	return func(r *MutationRequest) { change(&r.Patch[0]) }
}

func crowd(n int) []FieldChange {
	changes := make([]FieldChange, n)
	for i := range changes {
		// Two segments that differ for every i: no change overlaps another.
		changes[i] = FieldChange{
			Path:   FieldPath{"field-" + string(rune('a'+i%26)), strings.Repeat("y", i/26+1)},
			Remove: true,
		}
	}
	return changes
}

// A request with a patch is valid only as an update with no input, and every refusal says nothing of the
// patch: not a path, not a key and not a value.
func TestAPatchRequestIsValidOnlyWhenBoundedAndUnambiguous(t *testing.T) {
	const secret = "hunter2-secret"
	half := strings.Repeat("v", MaxPatchBytes/2+1)
	removal := FieldChange{Path: FieldPath{"a"}, Remove: true}
	cases := []patchCase{
		{"valid", func(*MutationRequest) {}, ""},
		{"valid removal", withChanges(removal), ""},
		{"removal expecting", withChanges(FieldChange{Path: removal.Path, Remove: true, Expected: patchString(secret)}), ""},
		{"256 changes", withChanges(crowd(MaxPatchChanges)...), ""},
		{"257 changes", withChanges(crowd(MaxPatchChanges + 1)...), "RESOURCE_LIMIT"},
		{"an input as well", func(r *MutationRequest) {
			r.Input = Value{Kind: "map", Map: map[string]Value{"secret": *patchString(secret)}}
		}, "INVALID_REQUEST"},
		{"a null input as well", func(r *MutationRequest) { r.Input = Value{Kind: "null"} }, "INVALID_REQUEST"},
		{"an explicit zero input", func(r *MutationRequest) { r.Input = Value{} }, ""},
		{"no changes", withChanges(), "INVALID_REQUEST"},
		{"a patch of a create", func(r *MutationRequest) { r.Operation = "create" }, "INVALID_REQUEST"},
		{"a patch of a delete", func(r *MutationRequest) { r.Operation = "delete" }, "INVALID_REQUEST"},
		{"a value and a removal", withChange(func(c *FieldChange) {
			c.Remove, c.Value = true, patchString(secret)
		}), "INVALID_REQUEST"},
		{"neither value nor removal", withChange(func(c *FieldChange) { c.Value = nil }), "INVALID_REQUEST"},
		{"no path", withPath(), "INVALID_REQUEST"},
		{"a 17 segment path", withPath(strings.Split(strings.Repeat("k,", 16)+"k", ",")...), "RESOURCE_LIMIT"},
		{"a 257 byte segment", withPath(strings.Repeat("k", 257)), "RESOURCE_LIMIT"},
		{"an empty segment", withPath("spec", ""), "INVALID_REQUEST"},
		{"a wildcard segment", withPath("spec", "*"+secret), "INVALID_REQUEST"},
		{"a filter segment", withPath("spec", "[?(@."+secret+")]"), "INVALID_REQUEST"},
		{"an index segment", withPath("spec", "0"), "INVALID_REQUEST"},
		{"an index with a leading 0", withPath("spec", "01"), "INVALID_REQUEST"},
		// The names of inherited members are plain keys in a patch.
		{"an inherited member", withPath("__proto__", "polluted"), ""},
		{"a constructor", withPath("constructor"), ""},
		{"the end of a list", withPath("spec", "-"), "INVALID_REQUEST"},
		{"a key that holds a dash", withPath("spec", "-a"), ""},
		{"an expectation of absence", withChange(func(c *FieldChange) {
			c.Expected, c.ExpectAbsent = nil, true
		}), ""},
		{"an expected value and an expected absence", withChange(func(c *FieldChange) {
			c.ExpectAbsent = true
		}), "INVALID_REQUEST"},
		{"a control character", withPath("spec\u0000" + secret), "INVALID_REQUEST"},
		{"a bidirectional override", withPath("spec\u202e" + secret), "INVALID_REQUEST"},
		{"two changes of one place", func(r *MutationRequest) { r.Patch = append(r.Patch, r.Patch[0]) }, "INVALID_REQUEST"},
		{"a place inside another", func(r *MutationRequest) {
			r.Patch = append(r.Patch, FieldChange{Path: FieldPath{"spec"}, Value: patchString(secret)})
		}, "INVALID_REQUEST"},
		{"an invalid value", withChange(func(c *FieldChange) {
			c.Value = &Value{Kind: "int64", Int: "01"}
		}), "INVALID_REQUEST"},
		{"an invalid expected value", withChange(func(c *FieldChange) {
			c.Expected = &Value{Kind: "string", Bool: true}
		}), "INVALID_REQUEST"},
		{"a value over the byte limit", withChange(func(c *FieldChange) {
			c.Value = patchString(strings.Repeat("v", MaxPatchBytes+1))
		}), "RESOURCE_LIMIT"},
		{"values that add up to it", withChanges(
			FieldChange{Path: FieldPath{"a"}, Value: patchString(half)},
			FieldChange{Path: FieldPath{"b"}, Value: patchString(half)},
		), "RESOURCE_LIMIT"},
	}
	for _, tc := range cases {
		request := patchRequest(false)
		tc.mutate(&request)
		err := ValidateMutationRequest(request)
		if got := ErrorCode(err); tc.want == "" && err != nil || tc.want != "" && got != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
			continue
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error repeats the patch: %v", tc.name, err)
		}
	}
}

// A request that says nothing of a patch is the request it always was: an empty Input is still refused.
func TestARequestWithNoInputAndNoPatchIsStillRefused(t *testing.T) {
	request := dryRunRequest("update", false)
	request.Input = Value{}
	if err := ValidateMutationRequest(request); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("an update with no input and no patch: %v", err)
	}
}

// The paths of a patch and the paths of a presentation are different rules: a host that moves a refused change up
// to its parent map asks ValidatePatchPath, and the answer never names the segment.
func TestValidatePatchPathIsValueFreeAndKeepsPresentationPathsApart(t *testing.T) {
	const secret = "hunter2-secret"
	for name, tc := range map[string]struct {
		path FieldPath
		want string
	}{
		"plain keys":         {FieldPath{"spec", "replicas"}, ""},
		"an inherited name":  {FieldPath{"__proto__"}, ""},
		"a key with a tilde": {FieldPath{"a~b", "c/d"}, ""},
		"no segment":         {nil, "INVALID_REQUEST"},
		"a wildcard":         {FieldPath{"*" + secret}, "INVALID_REQUEST"},
		"an index":           {FieldPath{"spec", "007"}, "INVALID_REQUEST"},
		"the end of a list":  {FieldPath{"-"}, "INVALID_REQUEST"},
		"too many segments":  {FieldPath(strings.Split(strings.Repeat("k,", 16)+"k", ",")), "RESOURCE_LIMIT"},
		"a long segment":     {FieldPath{strings.Repeat("k", MaxFieldPathSegmentBytes+1)}, "RESOURCE_LIMIT"},
	} {
		err := ValidatePatchPath(tc.path)
		if got := ErrorCode(err); tc.want == "" && err != nil || tc.want != "" && got != tc.want {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error repeats the path: %v", name, err)
		}
	}
	// A presentation path still refuses the names of inherited members.
	if err := validateFieldPath(FieldPath{"__proto__"}); err == nil {
		t.Error("a presentation path admits an inherited member")
	}
}

func TestConflictFieldsIsBoundedAndPublic(t *testing.T) {
	long := FieldPath{strings.Repeat("k", MaxFieldPathSegmentBytes), "x"}
	var paths []FieldPath
	for i := range 40 {
		paths = append(paths, FieldPath{"place", strings.Repeat("p", i+1)})
	}
	paths = append([]FieldPath{long}, paths...)
	fields := ConflictFields("The value changed since it was read.", paths...)
	if len(fields) != MaxConflictFields {
		t.Fatalf("%d places, want the first %d that fit", len(fields), MaxConflictFields)
	}
	if _, ok := fields[long.Pointer()]; ok {
		t.Fatal("a pointer over the key limit was kept")
	}
	if _, ok := fields[FieldPath{"place", "p"}.Pointer()]; !ok {
		t.Fatal("the first place that fits was dropped")
	}
	for key, sentence := range fields {
		if len(key) > MaxConflictKeyBytes || len(sentence) > MaxConflictSentenceLen {
			t.Fatalf("a field of %d and %d bytes is over the transport's bounds", len(key), len(sentence))
		}
	}
	for name, sentence := range map[string]string{
		"empty": "", "too long": strings.Repeat("s", MaxConflictSentenceLen+1), "a control": "bad\x00",
	} {
		if got := ConflictFields(sentence, FieldPath{"a"}); got != nil {
			t.Errorf("a sentence that is %s gave %v", name, got)
		}
	}
	if got := ConflictFields("Changed.", long); got != nil {
		t.Fatalf("no place fits and the map is %v", got)
	}
}

func TestAFieldPathIsAJSONPointerWithItsKeysEscaped(t *testing.T) {
	for _, tc := range []struct {
		path FieldPath
		want string
	}{
		{FieldPath{"spec", "replicas"}, "/spec/replicas"},
		{FieldPath{"a/b"}, "/a~1b"},
		{FieldPath{"a", "b"}, "/a/b"},
		{FieldPath{"a~b"}, "/a~0b"},
		{FieldPath{"~1"}, "/~01"},
		{FieldPath{"~/"}, "/~0~1"},
		{FieldPath{"metadata", "labels", "app.kubernetes.io/name"}, "/metadata/labels/app.kubernetes.io~1name"},
		{nil, ""},
	} {
		if got := tc.path.Pointer(); got != tc.want {
			t.Errorf("%q: %q, want %q", []string(tc.path), got, tc.want)
		}
	}
}

func patchWireRequest() MutationRequest {
	request := dryRunWireRequest()
	request.Input = Value{}
	request.Patch = []FieldChange{
		{Path: FieldPath{"spec", "replicas"}, Value: patchInt("3"), Expected: patchInt("2")},
		{Path: FieldPath{"metadata", "labels", "tier"}, Remove: true, Expected: patchString("web")},
		{Path: FieldPath{"spec", "note"}, Value: &Value{Kind: "null"}},
		{Path: FieldPath{"spec", "fresh"}, Value: patchString("new"), ExpectAbsent: true},
		// A key that names a member every object inherits is plain data in a value.
		{Path: FieldPath{"spec", "template"}, Value: &Value{Kind: "map", Map: map[string]Value{
			"__proto__": {Kind: "map", Map: map[string]Value{"polluted": {Kind: "bool", Bool: true}}},
		}}},
	}
	return request
}

func TestAFieldPatchSurvivesTheWire(t *testing.T) {
	request := patchWireRequest()
	adapterRoundTrip(t, request, ToProtoMutationRequest, FromProtoMutationRequest)
	p, err := ToProtoMutationRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if p.GetInput() != nil || len(p.GetPatch()) != 5 {
		t.Fatalf("the wire carries input %v and %d changes", p.GetInput(), len(p.GetPatch()))
	}
	back, err := FromProtoMutationRequest(p)
	if err != nil {
		t.Fatal(err)
	}
	if back.Patch[1].Value != nil || !back.Patch[1].Remove || back.Patch[1].Expected.String != "web" ||
		back.Patch[0].Expected.Int != "2" || back.Patch[2].Expected != nil || back.Patch[2].Value.Kind != "null" {
		t.Fatalf("the presence of a value or an expectation did not survive: %+v", back.Patch)
	}
	if !back.Patch[3].ExpectAbsent || back.Patch[3].Expected != nil || back.Patch[2].ExpectAbsent {
		t.Fatalf("the expectation of absence did not survive: %+v", back.Patch)
	}
	if got := back.Patch[4].Value.Map["__proto__"].Map["polluted"]; got.Kind != "bool" || !got.Bool {
		t.Fatalf("a key that names an inherited member was not kept as data: %+v", back.Patch[4].Value)
	}
}

func TestAFieldPatchSurvivesJSONAndJSONIsStrict(t *testing.T) {
	request := patchWireRequest()
	encoded, err := json.Marshal(request)
	if err != nil || strings.Contains(string(encoded), `"input"`) {
		t.Fatalf("JSON: %s, %v", encoded, err)
	}
	var decoded MutationRequest
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decoded: %v", err)
	}
	if len(decoded.Patch) != 5 || !zeroValue(decoded.Input) || decoded.Patch[1].Value != nil ||
		!decoded.Patch[3].ExpectAbsent || !strings.Contains(string(encoded), `"expectedAbsent":true`) {
		t.Fatalf("decoded: %+v", decoded)
	}
	input, err := json.Marshal(Value{Kind: "map", Map: map[string]Value{}})
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(input, new(Value)); err != nil {
		t.Fatalf("the input of this test is not a value: %v", err)
	}
	for name, mutate := range map[string]func(string) string{
		"a duplicate member of a change": func(s string) string {
			return strings.Replace(s, `"remove":true`, `"remove":true,"remove":false`, 1)
		},
		"an unknown member of a change": func(s string) string {
			return strings.Replace(s, `"remove":true`, `"remove":true,"force":true`, 1)
		},
		"an input beside the patch": func(s string) string {
			return strings.Replace(s, `"patch":`, `"input":`+string(input)+`,"patch":`, 1)
		},
		"a null change": func(s string) string { return strings.Replace(s, `"patch":[`, `"patch":[null,`, 1) },
	} {
		if err = json.Unmarshal([]byte(mutate(string(encoded))), new(MutationRequest)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	whole, err := json.Marshal(dryRunWireRequest())
	if err != nil || strings.Contains(string(whole), "patch") {
		t.Fatalf("a request without a patch spells one in JSON: %s, %v", whole, err)
	}
	noInput := strings.Replace(string(whole), `"input":`, `"nput":`, 1)
	if err = json.Unmarshal([]byte(noInput), new(MutationRequest)); err == nil {
		t.Fatal("a request with neither an input nor a patch was accepted")
	}
}

func cloneInput(t *testing.T, p *resourcepb.MutationInput) *resourcepb.MutationInput {
	t.Helper()
	clone, ok := proto.Clone(p).(*resourcepb.MutationInput)
	if !ok {
		t.Fatal("the clone of a mutation input is not one")
	}
	return clone
}

// A patch is bounded before the list that holds it is allocated, and a request with a patch and an input is not
// the form the encoder writes.
func TestAFieldPatchIsBoundedWhereItIsDecoded(t *testing.T) {
	p, err := ToProtoMutationRequest(patchWireRequest())
	if err != nil {
		t.Fatal(err)
	}
	crowded := cloneInput(t, p)
	crowded.Patch = make([]*resourcepb.FieldChange, MaxPatchChanges+1)
	for i := range crowded.GetPatch() {
		crowded.Patch[i] = &resourcepb.FieldChange{}
	}
	if _, err = FromProtoMutationRequest(crowded); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("%d changes: %v", len(crowded.GetPatch()), err)
	}
	deep := cloneInput(t, p)
	deep.Patch[0].Path.Segments = make([]string, MaxFieldPathSegments+1)
	if _, err = FromProtoMutationRequest(deep); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("a path of %d segments: %v", len(deep.GetPatch()[0].GetPath().GetSegments()), err)
	}
	both := cloneInput(t, p)
	both.Input = &resourcepb.Value{Selection: &resourcepb.Value_NullValue{NullValue: &resourcepb.NullValue{}}}
	if _, err = FromProtoMutationRequest(both); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("an input and a patch: %v", err)
	}
	missing := cloneInput(t, p)
	missing.Patch[1] = nil
	if _, err = FromProtoMutationRequest(missing); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a missing change: %v", err)
	}
}
