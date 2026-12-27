package resourcev2

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// scaleActions are an action with a form state and defaults, and the read that fills its form.
func scaleActions() []sdkaction.Descriptor {
	closed := false
	return []sdkaction.Descriptor{{
		ID: "scale", Label: "Scale", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite, FormState: "read-scale",
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"replicas": {Type: sdkaction.SchemaInteger, Title: "Replicas", Minimum: sdkaction.Number("0")},
			"force":    {Type: sdkaction.SchemaBoolean, Default: json.RawMessage(`true`)},
			"wait": {
				Type:    sdkaction.SchemaString,
				Enum:    []string{"none", "ready"},
				Default: json.RawMessage(`"ready"`),
			},
			"options": {Type: sdkaction.SchemaObject, Properties: map[string]sdkaction.SchemaProperty{
				"grace": {Type: sdkaction.SchemaNumber, Default: json.RawMessage(`30.5`)},
			}},
		}, Required: []string{"replicas"}, AdditionalProperties: &closed},
	}, {
		ID: "read-scale", Label: "Read scale", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead,
	}}
}

func scaleController(t *testing.T, actions []sdkaction.Descriptor, seen *Value) (*Controller[string], context.Context) {
	t.Helper()
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type", Actions: actions,
		Action: func(_ context.Context, _ *string, request ActionRequest) (Value, error) {
			if request.Action != "read-scale" {
				*seen = request.Input
				return Value{Kind: "null"}, nil
			}
			return FormState{Fields: map[string]FieldState{"replicas": {
				Current: &Value{
					Kind: "int64",
					Int:  "3",
				}, Minimum: &Value{Kind: "int64", Int: "2"}, Maximum: &Value{Kind: "int64", Int: "8"},
				Unit: "replicas", SetBy: "HorizontalPodAutoscaler web",
			}}}.Value()
		},
	}}
	controller := newTestController(t, cfg)
	return controller, acceptedControllerContext(context.Background(), t, controller)
}

func runScaleAction(ctx context.Context, t *testing.T, c *Controller[string], id string, input Value) Value {
	t.Helper()
	out, err := c.Action(ctx, ActionRequest{
		Route: controllerTarget().Route, Reference: ResourceReference{Address: controllerAddress()}, Action: id, Input: input,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// What a plugin declares conforms when the named read runs and its answer parses against the action it fills, and when
// a property that is not sent reaches the handler as the stated default.
func TestConformanceOfFormStateAndDefaults(t *testing.T) {
	var seen Value
	actions := scaleActions()
	c, ctx := scaleController(t, actions, &seen)

	state, err := ParseFormState(
		runScaleAction(ctx, t, c, actions[0].FormState, Value{Kind: "map"}),
		*actions[0].ParamsSchema,
	)
	if err != nil {
		t.Fatal(err)
	}
	field := state.Fields["replicas"]
	if field.Current == nil || field.Current.Int != "3" || field.Minimum.Int != "2" || field.Maximum.Int != "8" ||
		field.SetBy == "" {
		t.Fatalf("form state: %+v", field)
	}

	sent := Value{Kind: "map", Map: map[string]Value{"replicas": {Kind: "int64", Int: "5"}, "options": {Kind: "map"}}}
	runScaleAction(ctx, t, c, "scale", sent)
	want := map[string]Value{
		"replicas": {Kind: "int64", Int: "5"},
		"force":    {Kind: "bool", Bool: true},
		"wait":     {Kind: "string", String: "ready"},
		"options":  {Kind: "map", Map: map[string]Value{"grace": {Kind: "double", Double: 30.5}}},
	}
	if !reflect.DeepEqual(seen.Map, want) {
		t.Fatalf("the handler saw %#v", seen.Map)
	}
	if len(sent.Map) != 2 || sent.Map["options"].Map != nil {
		t.Fatalf("the caller's input was changed: %#v", sent.Map)
	}

	runScaleAction(ctx, t, c, "scale", Value{Kind: "map", Map: map[string]Value{
		"replicas": {Kind: "int64", Int: "5"}, "force": {Kind: "bool"}, "wait": {Kind: "string", String: "none"},
	}})
	if seen.Map["force"].Bool || seen.Map["wait"].String != "none" || len(seen.Map) != 3 {
		t.Fatalf("a sent value was replaced, or an object that was not sent was made: %#v", seen.Map)
	}
}

// The read that FormState names is checked where the plugin declares its actions.
func TestFormStateNamesAReadThatAFormCanRun(t *testing.T) {
	for name, test := range map[string]struct {
		change   func(read *sdkaction.Descriptor) (listed bool)
		declared bool
	}{
		"a read":            {func(*sdkaction.Descriptor) bool { return true }, true},
		"an optional input": {func(r *sdkaction.Descriptor) bool { r.ParamsSchema = &sdkaction.Schema{}; return true }, true},
		"not declared":      {func(*sdkaction.Descriptor) bool { return false }, false},
		"a write":           {func(r *sdkaction.Descriptor) bool { r.Effect = sdkaction.EffectWrite; return true }, false},
		"of another scope":  {func(r *sdkaction.Descriptor) bool { r.Scope = sdkaction.ScopeType; return true }, false},
		"streaming":         {func(r *sdkaction.Descriptor) bool { r.Streaming = true; return true }, false},
		"with a confirmation": {func(r *sdkaction.Descriptor) bool {
			r.Confirmation = &sdkaction.Confirmation{Title: "Read?", Label: "Read"}
			return true
		}, false},
		"with a required input": {func(r *sdkaction.Descriptor) bool {
			of := map[string]sdkaction.SchemaProperty{"of": {Type: sdkaction.SchemaString}}
			r.ParamsSchema = &sdkaction.Schema{Properties: of, Required: []string{"of"}}
			return true
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			actions := scaleActions()
			if !test.change(&actions[1]) {
				actions = actions[:1]
			}
			cfg := controllerConfig()
			cfg.Registrations = []Registration[string]{{
				Type: "opaque/type", Actions: actions,
				Action: func(context.Context, *string, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil },
				StreamAction: func(
					context.Context, *string, ActionRequest,
					chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation],
				) error {
					return nil
				},
			}}
			controller, err := NewController(cfg)
			if (err == nil) != test.declared {
				t.Fatalf("declared=%v, want %v: %v", err == nil, test.declared, err)
			}
			if controller != nil {
				_ = controller.Close()
			}
		})
	}
}

// A host resolves a run against a list that holds that action alone, and scoped registrations may differ in their
// reads: in neither does the action that names a read get lost.
func TestAListWithoutTheReadKeepsTheAction(t *testing.T) {
	scale := scaleActions()[0]
	request := ActionRequest{
		Route: controllerTarget().Route, Reference: ResourceReference{Address: controllerAddress()}, Action: "scale",
		Input: Value{Kind: "map", Map: map[string]Value{"replicas": {Kind: "int64", Int: "1"}}},
	}
	descriptor, err := ResolveActionDescriptor(
		context.Background(),
		optionalActionCatalog{[]sdkaction.Descriptor{scale}},
		request,
		false,
	)
	if err != nil || descriptor == nil || descriptor.FormState != "read-scale" {
		t.Fatalf("resolved alone: %#v %v", descriptor, err)
	}
	if err = ValidateActionDescriptorRequest(request, scale, false); err != nil {
		t.Fatal(err)
	}

	first, second := scaleActions(), scaleActions()
	second[1].Label = "Read the scale"
	scoped := func(east []sdkaction.Descriptor) *Controller[string] {
		cfg := controllerConfig()
		original := cfg.Catalog
		cfg.Catalog = func(ctx context.Context, request CatalogRequest) (Catalog, error) {
			catalog, catalogErr := original(ctx, request)
			catalog.Types[0].QueryDimensions = []Dimension{{Name: "region"}}
			catalog.Types[0].Capabilities = []Capability{
				{Operation: OperationAction, Scope: QueryScope{{Dimension: "region", Match: ScopeAny}}},
			}
			return catalog, catalogErr
		}
		handler := func(context.Context, *string, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil }
		cfg.Registrations = []Registration[string]{
			{Type: "opaque/type", Scope: scopedActionScope("west"), Actions: first, Action: handler},
			{Type: "opaque/type", Scope: scopedActionScope("east"), Actions: east, Action: handler},
		}
		return newTestController(t, cfg)
	}
	controller := scoped(second)
	listed, err := controller.GetActions(context.Background(), controllerTarget().Route, "opaque/type")
	if err != nil || len(listed) != 1 || listed[0].ID != "scale" {
		t.Fatalf("listed: %#v %v", listed, err)
	}

	second = scaleActions()
	force := second[0].ParamsSchema.Properties["force"]
	force.Default = json.RawMessage(`false`)
	second[0].ParamsSchema.Properties["force"] = force
	controller = scoped(second)
	listed, err = controller.GetActions(context.Background(), controllerTarget().Route, "opaque/type")
	if err != nil || len(listed) != 1 || listed[0].ID != "read-scale" {
		t.Fatalf("scopes that differ in a default were merged: %#v %v", listed, err)
	}
}

// A run is pinned to the declaration as it is, or as a host that does not read the form hints was sent it.
func TestAPinHoldsTheDeclarationOrItsStrippedForm(t *testing.T) {
	declared := scaleActions()[0]
	other := declared.Clone()
	force := other.ParamsSchema.Properties["force"]
	force.Default = json.RawMessage(`false`)
	other.ParamsSchema.Properties["force"] = force
	request := ActionRequest{
		Route: controllerTarget().Route, Reference: ResourceReference{Address: controllerAddress()}, Action: "scale",
		Input: Value{Kind: "map", Map: map[string]Value{"replicas": {Kind: "int64", Int: "1"}}},
	}
	for name, test := range map[string]struct {
		pin  sdkaction.Descriptor
		code string
	}{
		"the declaration":           {declared, ""},
		"what an older host reads":  {declared.WithoutFormHints(), ""},
		"another default":           {other, "RESET_REQUIRED"},
		"another default, stripped": {other.WithoutFormHints(), ""},
	} {
		t.Run(name, func(t *testing.T) {
			request.ExpectedDescriptor = &test.pin
			if err := ValidateActionDescriptorRequest(request, declared, false); ErrorCode(err) != test.code {
				t.Fatalf("pinned: %v", err)
			}
		})
	}
}

func TestParseFormState(t *testing.T) {
	params := sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
		"replicas": {Type: sdkaction.SchemaInteger},
		"ratio":    {Type: sdkaction.SchemaNumber},
		"paused":   {Type: sdkaction.SchemaBoolean},
		"strategy": {Type: sdkaction.SchemaString},
		"options":  {Type: sdkaction.SchemaObject},
	}}
	type values = map[string]Value
	text := func(s string) Value { return Value{Kind: "string", String: s} }
	object := func(of values) Value { return Value{Kind: "map", Map: of} }
	long := func(letter string, most int) Value { return text(strings.Repeat(letter, most+1)) }
	whole := func(s string) Value { return Value{Kind: "int64", Int: s} }
	field := func(name string, members map[string]Value) Value {
		return Value{
			Kind: "map",
			Map: values{
				"fields": {Kind: "map", Map: values{name: {Kind: "map", Map: members}}},
				"later":  text("x"),
			},
		}
	}
	for name, test := range map[string]struct {
		value Value
		ok    bool
	}{
		"an integer": {field("replicas", values{"current": whole("0"), "later": text("x")}), true},
		"a number": {
			field("ratio", values{"current": {Kind: "double", Double: 0.5}, "maximum": whole("1")}), true,
		},
		"a boolean":                {field("paused", values{"current": {Kind: "bool"}}), true},
		"a string":                 {field("strategy", values{"current": text("Recreate")}), true},
		"no field":                 {Value{Kind: "map", Map: values{"fields": {Kind: "map"}}}, true},
		"no fields member":         {Value{Kind: "map", Map: values{"replicas": whole("1")}}, false},
		"not a map":                {text("3"), false},
		"fields that are no map":   {Value{Kind: "map", Map: values{"fields": text("x")}}, false},
		"a field that is no map":   {object(values{"fields": object(values{"replicas": whole("1")})}), false},
		"text for an integer":      {field("replicas", values{"current": text("3")}), false},
		"a fraction for a integer": {field("replicas", values{"current": {Kind: "double", Double: 1.5}}), false},
		"a number for a boolean":   {field("paused", values{"current": whole("1")}), false},
		"a current of an object":   {field("options", values{"current": text("x")}), false},
		"a bound of a string":      {field("strategy", values{"minimum": whole("1")}), false},
		"an empty range":           {field("replicas", values{"minimum": whole("3"), "maximum": whole("2")}), false},
		"a current too long":       {field("strategy", values{"current": long("x", maxFormStateCurrent)}), false},
		"a unit too long":          {field("replicas", values{"unit": long("u", maxFormStateUnit)}), false},
		"a setBy too long":         {field("replicas", values{"setBy": long("s", maxFormStateSetBy)}), false},
		"a setBy of two lines":     {field("replicas", values{"setBy": text("web\nand more")}), false},
		"a setBy that turns text":  {field("replicas", values{"setBy": text("web \u202egpj.exe")}), false},
		"a unit that is no text":   {field("replicas", values{"unit": whole("1")}), false},
	} {
		t.Run(name, func(t *testing.T) {
			state, err := ParseFormState(test.value, params)
			if (err == nil) != test.ok {
				t.Fatalf("parsed %+v: %v", state, err)
			}
		})
	}

	state, err := ParseFormState(field("replicas", map[string]Value{"current": whole("0")}), params)
	if got := state.Fields["replicas"]; err != nil || got.Current == nil || got.Current.Int != "0" ||
		got.Minimum != nil ||
		got.Unit != "" {
		t.Fatalf("absent and zero were mixed up: %+v %v", got, err)
	}
	state, err = ParseFormState(field("elsewhere", map[string]Value{"current": whole("1")}), params)
	if err != nil || len(state.Fields) != 0 {
		t.Fatalf("a field that is no property was kept: %+v %v", state, err)
	}
	if _, err = (FormState{Fields: map[string]FieldState{"replicas": {SetBy: "a\nb"}}}).Value(); err == nil {
		t.Fatal("a plugin wrote a state that a host refuses")
	}
}

// Only an action's declaration is stripped for a host that does not read the hints, so no other schema takes them.
func TestANativeQueryInputTakesNoFormHints(t *testing.T) {
	for _, q := range []sdkaction.SchemaProperty{
		{Type: sdkaction.SchemaString, Title: "Query"}, {Type: sdkaction.SchemaString, Path: "/spec/q"},
	} {
		queries := []NativeQueryDescriptor{{Language: "sql", InputSchema: sdkaction.Schema{
			Properties: map[string]sdkaction.SchemaProperty{"q": q},
		}}}
		if err := validateNativeQueryDescriptors(queries); ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("admitted %+v: %v", q, err)
		}
	}
}

// A preview and a stream act on the stated defaults as a run does: what is previewed is what runs.
func TestDefaultsAreFilledForAPreviewAndAStream(t *testing.T) {
	forced := func() *sdkaction.Schema {
		return &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"force": {Type: sdkaction.SchemaBoolean, Default: json.RawMessage(`true`)},
		}}
	}
	var previewed, streamed Value
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type",
		Actions: []sdkaction.Descriptor{
			{ID: "apply", Label: "Apply", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
				Preview: sdkaction.PreviewDryRun, ParamsSchema: forced()},
			{ID: "watch", Label: "Watch", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
				Streaming: true, ParamsSchema: forced()},
		},
		Action: func(context.Context, *string, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil },
		PreviewAction: func(_ context.Context, _ *string, request ActionRequest) (sdkaction.Preview, error) {
			previewed = request.Input
			return sdkaction.Preview{}, nil
		},
		StreamAction: func(
			_ context.Context, _ *string, request ActionRequest,
			_ chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation],
		) error {
			streamed = request.Input
			return nil
		},
	}}
	c := newTestController(t, cfg)
	ctx := acceptedControllerContext(context.Background(), t, c)
	request := ActionRequest{
		Route: controllerTarget().Route, Reference: ResourceReference{Address: controllerAddress()},
		Action: "apply", Input: Value{Kind: "map"},
	}
	if _, err := c.PreviewAction(ctx, request); err != nil {
		t.Fatal(err)
	}
	request.Action = "watch"
	events := make(chan sdkaction.Event[Value, ResourceOperationError, ActivityPresentation], 1)
	if err := c.StreamAction(ctx, request, events); err != nil {
		t.Fatal(err)
	}
	for lane, input := range map[string]Value{"preview": previewed, "stream": streamed} {
		if !input.Map["force"].Bool {
			t.Errorf("%s was given %#v", lane, input.Map)
		}
	}
}

// A host shows what a run will be given with the same function, and sends its input as it was.
func TestFillActionDefaultsChangesNothingItIsGiven(t *testing.T) {
	descriptor := scaleActions()[0]
	input := Value{Kind: "map", Map: map[string]Value{"replicas": {Kind: "int64", Int: "5"}}}
	filled, err := FillActionDefaults(&descriptor, input)
	if err != nil || !filled.Map["force"].Bool || filled.Map["wait"].String != "ready" || len(input.Map) != 1 {
		t.Fatalf("filled %#v from %#v: %v", filled.Map, input.Map, err)
	}
	if got, nothing := FillActionDefaults(nil, input); nothing != nil || !reflect.DeepEqual(got, input) {
		t.Fatalf("an action nobody described was filled: %#v, %v", got, nothing)
	}
}

// namedItems is an action whose list elements each have a string property with a default of size bytes.
func namedItems(size int) sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: "apply", Label: "Apply", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"items": {Type: sdkaction.SchemaArray, Items: &sdkaction.SchemaProperty{
				Type: sdkaction.SchemaObject, Properties: map[string]sdkaction.SchemaProperty{
					"name": {Type: sdkaction.SchemaString, Default: json.RawMessage(`"` + strings.Repeat("n", size) + `"`)},
				},
			}},
		}},
	}
}

func emptyItems(count int) Value {
	items := make([]Value, count)
	for i := range items {
		items[i] = Value{Kind: "map"}
	}
	return Value{Kind: "map", Map: map[string]Value{"items": {Kind: "list", List: items}}}
}

// One default is read once, however many elements take it.
func TestADefaultIsConvertedOncePerFill(t *testing.T) {
	// Long: the JSON decoder shares short strings by itself.
	descriptor := namedItems(4 << 10)
	full, err := FillActionDefaults(&descriptor, emptyItems(2))
	if err != nil {
		t.Fatal(err)
	}
	filled := full.Map["items"].List
	if unsafe.StringData(filled[0].Map["name"].String) != unsafe.StringData(filled[1].Map["name"].String) {
		t.Fatal("each element has its own copy of the default")
	}
}

// What the defaults add is bounded like what was sent: a run over the limits is refused before its handler.
func TestInputThatDefaultsMakeTooLargeIsRefused(t *testing.T) {
	ran := false
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{{
		Type:    "opaque/type",
		Actions: []sdkaction.Descriptor{namedItems(32 << 10)},
		Action: func(context.Context, *string, ActionRequest) (Value, error) {
			ran = true
			return Value{Kind: "null"}, nil
		},
	}}
	c := newTestController(t, cfg)
	_, err := c.Action(acceptedControllerContext(context.Background(), t, c), ActionRequest{
		Route: controllerTarget().Route, Reference: ResourceReference{Address: controllerAddress()},
		Action: "apply", Input: emptyItems(10_000),
	})
	if err == nil || ran {
		t.Fatalf("10,000 defaults of 32 KiB were given to the handler (ran %v, err %v)", ran, err)
	}
}

// A double bound is the number the double is, not the number its shortest decimal text says.
func TestAFormStateComparesADoubleBoundExactly(t *testing.T) {
	whole := &Value{Kind: "int64", Int: "1000000000000000110"}
	double := &Value{Kind: "double", Double: 1000000000000000128}
	state := FormState{Fields: map[string]FieldState{"size": {Minimum: whole, Maximum: double}}}
	if _, err := state.Value(); err != nil {
		t.Errorf("a range that holds numbers was refused: %v", err)
	}
	state.Fields["size"] = FieldState{Minimum: double, Maximum: whole}
	if _, err := state.Value(); err == nil {
		t.Error("an inverted range was admitted")
	}
}
