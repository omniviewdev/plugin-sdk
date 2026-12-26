package signals_test

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func fields(names ...string) []signals.SourceField {
	out := make([]signals.SourceField, len(names))
	for i, name := range names {
		out[i] = signals.SourceField{Name: name}
	}
	return out
}

// typedForm offers two products with fields of their own.
func typedForm() signals.Form {
	return signals.Form{
		Fields: []signals.SettingField{
			{Name: "url", Type: signals.SettingURL, Required: true},
			{Name: "username", Type: signals.SettingText},
			{Name: "note", Type: signals.SettingText},
		},
		CredentialSlots: []signals.CredentialSlot{{Name: "bearer"}},
		Types: []signals.SourceType{
			{
				ID: "prometheus", Name: "Prometheus", Description: "A metrics server you run.", Icon: "SiPrometheus",
				Kinds: []signals.Kind{signals.KindSeries, signals.KindNumeric}, Fields: fields("url", "note"),
			},
			{
				ID: "grafana_cloud", Name: "Grafana Cloud", Icon: "brand:grafana",
				Kinds: []signals.Kind{signals.KindSeries}, TriesSignIn: true,
				Fields: []signals.SourceField{
					{Name: "url", Required: true, Help: "The address of your stack.", Example: "https://acme.grafana.net"},
					{Name: "username", Required: true},
				},
			},
		},
	}
}

func testedResult(change func(*signals.TestResult)) signals.ConfigureResponse {
	r := &signals.TestResult{
		OK: true,
		Checks: []signals.TestCheck{
			{Step: signals.CheckAnswered, Result: signals.CheckPassed, Milliseconds: 34},
			{Step: signals.CheckSignedIn, Result: signals.CheckSkipped},
			{Step: signals.CheckHasData, Result: signals.CheckPassed, Milliseconds: 120},
		},
		Sample: &signals.TestSample{
			Name: "CPU in use", Unit: "cores", Value: 3.42,
			Points: []signals.SamplePoint{{Time: testStart, Value: 3.1}, {Time: testStart + testStep, Value: 3.42}},
		},
	}
	if change != nil {
		change(r)
	}
	return signals.ConfigureResponse{Test: r}
}

func samplePoints(n int) []signals.SamplePoint {
	out := make([]signals.SamplePoint, n)
	for i := range out {
		out[i] = signals.SamplePoint{Time: testStart + int64(i), Value: float64(i)}
	}
	return out
}

func unsavedTest() signals.ConfigureRequest {
	d := datasource(nil)
	return configureWith(func(r *signals.ConfigureRequest) { r.Test = &d })
}

func TestATypeIsHeldToItsForm(t *testing.T) {
	require.NoError(t, typedForm().Validate())
	for name, change := range map[string]func(*signals.Form){
		"a field that is not in the form":   func(f *signals.Form) { f.Types[0].Fields = fields("url", "token_url") },
		"a field twice":                     func(f *signals.Form) { f.Types[0].Fields = fields("url", "url") },
		"an unknown kind":                   func(f *signals.Form) { f.Types[0].Kinds = []signals.Kind{"traces"} },
		"a kind twice":                      func(f *signals.Form) { f.Types[0].Kinds = []signals.Kind{"logs", "logs"} },
		"an id twice":                       func(f *signals.Form) { f.Types[1].ID = "prometheus" },
		"an id that is no name":             func(f *signals.Form) { f.Types[0].ID = "Grafana Cloud" },
		"no name":                           func(f *signals.Form) { f.Types[0].Name = "" },
		"a control character in a name":     func(f *signals.Form) { f.Types[0].Name = "Prom\x1b[31m" },
		"a line break in a description":     func(f *signals.Form) { f.Types[0].Description = "one\ntwo" },
		"a description that holds a secret": func(f *signals.Form) { f.Types[0].Description = "https://u:p@metrics.example" },
		"a line break in an example":        func(f *signals.Form) { f.Types[1].Fields[0].Example = "a\nb" },
		"a secret in the help of a field":   func(f *signals.Form) { f.Types[1].Fields[0].Help = "https://u:p@m" },
		"a slot that is not in the form":    func(f *signals.Form) { f.Types[0].CredentialSlots = []string{"basic"} },
		"a slot twice": func(f *signals.Form) {
			f.Types[0].CredentialSlots = []string{"bearer", "bearer"}
		},
		"a sign-in with no URL":  func(f *signals.Form) { f.Types[1].Fields = fields("username") },
		"a sign-in with no slot": func(f *signals.Form) { f.CredentialSlots = nil },
	} {
		t.Run(name, func(t *testing.T) {
			form := typedForm()
			change(&form)
			requireRule(t, form.Validate(), signals.RuleSetting)
		})
	}
}

func typed(kind string, values ...string) signals.Datasource {
	d := signals.Datasource{ID: "d1", Name: "n", Type: kind}
	for i := 0; i < len(values); i += 2 {
		d.Values = append(d.Values, signals.SettingValue{Name: values[i], Value: values[i+1]})
	}
	return d
}

func requireRefusedAt(t *testing.T, err error, field string, row int) {
	t.Helper()
	var refusal *signals.Error
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, signals.RuleSetting, refusal.Rule)
	require.Equal(t, field, refusal.Field, refusal.Detail)
	require.Equal(t, row, refusal.Row, refusal.Detail)
}

func TestADatasourceOfATypeIsHeldToTheFieldsOfItsType(t *testing.T) {
	form := typedForm()
	require.NoError(t, form.Check(typed("prometheus", "url", "https://m")), "username is of the other type")
	// A product says what it requires, and the refusal says which field.
	requireRefusedAt(t, form.Check(typed("grafana_cloud", "url", "https://m")), "fields", 1)
	require.NoError(t, form.Check(typed("grafana_cloud", "url", "https://m", "username", "u")))
	requireRule(t, form.Check(typed("prometheus", "url", "https://m", "username", "u")), signals.RuleSetting)
	requireRule(t, form.Check(typed("loki", "url", "https://m")), signals.RuleSetting)
	// A host that knows no types shows every field, and is held to what the form requires, as before.
	require.NoError(t, form.Check(typed("", "url", "https://m")))
	requireRefusedAt(t, form.Check(typed("")), "fields", 0)
}

func TestADatasourceOfATypeUsesASlotOfItsType(t *testing.T) {
	form := typedForm()
	form.CredentialSlots = []signals.CredentialSlot{{Name: "bearer"}, {Name: "key"}}
	form.Types[0].CredentialSlots = []string{"bearer"}
	d := typed("prometheus", "url", "https://m")
	require.NoError(t, form.CheckSave(d), "a type may be saved with no sign-in")
	d.CredentialSlot = "bearer"
	require.NoError(t, form.CheckSave(d))
	d.CredentialSlot = "key"
	requireRefusedAt(t, form.Check(d), "credential_slots", 1)
	requireRefusedAt(t, form.CheckSave(d), "credential_slots", 1)

	form.Types[0].SignInRequired = true
	d.CredentialSlot = ""
	require.NoError(t, form.Check(d), "a test may be made with no sign-in")
	requireRefusedAt(t, form.CheckSave(d), "credential_slots", signals.NoRow)
}

func TestATestOfATypeAsksForItsURLsAndNothingElse(t *testing.T) {
	form := typedForm()
	form.Fields = append(form.Fields, signals.SettingField{Name: "other", Type: signals.SettingURL})
	require.NoError(t, form.CheckTest(typed("grafana_cloud", "url", "https://m")), "the username may be found")
	requireRefusedAt(t, form.CheckTest(typed("grafana_cloud")), "fields", 0)
	// Of two URLs, only those that the type requires.
	form.Types[0].Fields = []signals.SourceField{{Name: "url", Required: true}, {Name: "other"}}
	require.NoError(t, form.CheckTest(typed("prometheus", "url", "https://m")))
	requireRefusedAt(t, form.CheckTest(typed("prometheus", "other", "https://m")), "fields", 0)
	// A datasource with no type is held to what the form requires, as before.
	requireRefusedAt(t, form.CheckTest(typed("")), "fields", 0)
}

func TestASignInTestAsksForTheURLAndNothingElse(t *testing.T) {
	form := typedForm()
	d := typed("grafana_cloud", "url", "https://m")
	requireRule(t, form.CheckSignInTest(d), signals.RuleSetting)
	d.CredentialSlot = "bearer"
	require.NoError(t, form.CheckSignInTest(d), "the username may be what the test is made to find")
	requireRefusedAt(t, form.CheckSignInTest(func() signals.Datasource {
		out := typed("grafana_cloud")
		out.CredentialSlot = "bearer"
		return out
	}()), "fields", 0)
	d.Type = "prometheus"
	requireRule(t, form.CheckSignInTest(d), signals.RuleSetting)
}

func TestATypedSaveWithAPinnedSlotHasAURL(t *testing.T) {
	form := typedForm()
	form.Fields[0].Required = false
	form.CredentialSlots[0].Origins = []string{"https://metrics.example"}
	d := typed("prometheus")
	d.CredentialSlot = "bearer"
	requireRefusedAt(t, form.CheckSave(d), "credential_slots", 0)
	// A datasource with no type is held as before.
	d.Type = ""
	require.NoError(t, form.CheckSave(d))
}

func TestChecksAndASampleAreHeld(t *testing.T) {
	request := unsavedTest()
	require.NoError(t, testedResult(nil).Validate(request))
	require.NoError(t, testedResult(func(r *signals.TestResult) {
		r.Sample.Points = samplePoints(signals.MaxSamplePoints)
	}).Validate(request))
	for name, change := range map[string]func(*signals.TestResult){
		"61 points":                  func(r *signals.TestResult) { r.Sample.Points = samplePoints(61) },
		"a value that is no number":  func(r *signals.TestResult) { r.Sample.Value = math.NaN() },
		"a point that is infinite":   func(r *signals.TestResult) { r.Sample.Points[0].Value = math.Inf(1) },
		"points out of order":        func(r *signals.TestResult) { r.Sample.Points[1].Time = testStart },
		"a time beyond the range":    func(r *signals.TestResult) { r.Sample.Points[1].Time = signals.MaxSafeInt + 1 },
		"no name":                    func(r *signals.TestResult) { r.Sample.Name = "" },
		"a control character":        func(r *signals.TestResult) { r.Sample.Name = "cpu\x00" },
		"an unknown unit":            func(r *signals.TestResult) { r.Sample.Unit = "bananas" },
		"a sample of a failed test":  func(r *signals.TestResult) { r.OK = false },
		"an unknown step":            func(r *signals.TestResult) { r.Checks[0].Step = "paid" },
		"an unknown result":          func(r *signals.TestResult) { r.Checks[0].Result = "maybe" },
		"a step twice":               func(r *signals.TestResult) { r.Checks[1].Step = signals.CheckAnswered },
		"steps out of order":         func(r *signals.TestResult) { slices.Reverse(r.Checks) },
		"a time below zero":          func(r *signals.TestResult) { r.Checks[0].Milliseconds = -1 },
		"a time beyond the deadline": func(r *signals.TestResult) { r.Checks[0].Milliseconds = math.MaxInt64 },
		"passed after a failed step": func(r *signals.TestResult) {
			r.OK, r.Sample, r.Checks[0].Result = false, nil, signals.CheckFailed
		},
		"a passed test that was not answered": func(r *signals.TestResult) {
			r.Sample, r.Checks = nil, []signals.TestCheck{{Step: signals.CheckAnswered, Result: signals.CheckFailed}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, testedResult(change).Validate(request))
		})
	}
}

func TestAnIconThatIsNoNameIsLeftOutAndTheFormStays(t *testing.T) {
	form := typedForm()
	form.Types[0].Icon = "https://example.com/icon.svg"
	require.NoError(t, form.Validate())
	sent := signals.ConfigureResponse{Settings: &form}.ToProto()
	require.Empty(t, sent.GetSettings().GetTypes()[0].GetIcon())
	// And what a plugin that did not leave it out sent is read with none.
	sent.GetSettings().GetTypes()[0].Icon = "../icon.svg"
	read, err := signals.ConfigureResponseFromProto(sent)
	require.NoError(t, err)
	require.Empty(t, read.Settings.Types[0].Icon)
	require.Equal(t, "brand:grafana", read.Settings.Types[1].Icon)
}

func TestOfferedValuesAreHeld(t *testing.T) {
	saved := configureWith(func(r *signals.ConfigureRequest) { r.Test = &signals.Datasource{ID: "d1"} })
	offering := func(change func(*signals.TestResult)) signals.ConfigureResponse {
		return testedResult(func(r *signals.TestResult) {
			r.Choices = &signals.TestChoices{Field: "note", Choices: []signals.TestChoice{{Value: "a", Name: "Prod"}}}
			if change != nil {
				change(r)
			}
		})
	}
	require.NoError(t, offering(nil).Validate(saved))
	require.NoError(t, offering(nil).Validate(unsavedTest()), "an anonymous source offers values")
	for name, change := range map[string]func(*signals.TestResult){
		"a control character": func(r *signals.TestResult) { r.Choices.Choices[0].Name = "a\x1b" },
		"no name":             func(r *signals.TestResult) { r.Choices.Choices[0].Name = "" },
		"no value":            func(r *signals.TestResult) { r.Choices.Choices[0].Value = "" },
		"a value twice": func(r *signals.TestResult) {
			r.Choices.Choices = append(r.Choices.Choices, r.Choices.Choices[0])
		},
		"no field":              func(r *signals.TestResult) { r.Choices.Field = "" },
		"a refused sign-in too": func(r *signals.TestResult) { r.OK, r.Sample, r.Checks = false, nil, refusedSteps() },
	} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, offering(change).Validate(saved))
		})
	}
}

func refusedSteps() []signals.TestCheck {
	return []signals.TestCheck{{Step: signals.CheckSignedIn, Result: signals.CheckFailed}}
}

func TestASampleAndTypesAreCountedBeforeTheyAreDecoded(t *testing.T) {
	admitted := func(r signals.ConfigureResponse) error {
		return admit("ConfigureResponse", marshal(t, r.ToProto()))
	}
	sample := func(n int) signals.ConfigureResponse {
		return testedResult(func(r *signals.TestResult) { r.Sample.Points = samplePoints(n) })
	}
	require.NoError(t, admitted(sample(signals.MaxSamplePoints)))
	require.NoError(t, admitted(sample(4*signals.MaxSamplePoints)), "a later version may send more")
	requireRule(t, admitted(sample(4*signals.MaxSamplePoints+1)), signals.RuleWire)

	form := signals.Form{Types: make([]signals.SourceType, 4*signals.MaxSourceTypes+1)}
	requireRule(t, admitted(signals.ConfigureResponse{Settings: &form}), signals.RuleWire)
}

// oldSignals is the schema as it was before the members that this version adds: what a host or a plugin that was built
// then decodes with.
func oldSignals(t *testing.T) protoreflect.FileDescriptor {
	t.Helper()
	return without(t, map[string][]string{
		"SettingsForm": {"types"}, "Datasource": {"type"}, "TestResult": {"checks", "sample", "choices"},
	})
}

// without is the schema with none of the fields of the messages.
func without(t *testing.T, added map[string][]string) protoreflect.FileDescriptor {
	t.Helper()
	file := protodesc.ToFileDescriptorProto(signalspb.File_proto_v1_signals_signals_proto)
	for _, m := range file.GetMessageType() {
		m.Field = slices.DeleteFunc(m.GetField(), func(f *descriptorpb.FieldDescriptorProto) bool {
			return slices.Contains(added[m.GetName()], f.GetName())
		})
	}
	old, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	return old
}

// decodedByTheOld returns what a reader of the old schema keeps of a message.
func decodedByTheOld(t *testing.T, sent proto.Message, into proto.Message) {
	t.Helper()
	old := dynamicpb.NewMessage(oldSignals(t).Messages().ByName(sent.ProtoReflect().Descriptor().Name()))
	require.NoError(t, proto.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(marshal(t, sent), old))
	data := marshal(t, old)
	require.NoError(t, proto.Unmarshal(data, into))
}

// An old host ignores what a new plugin adds: the answer that it reads is the old one.
func TestAnOldHostSkipsTheNewMembers(t *testing.T) {
	form := typedForm()
	saved := datasource(func(d *signals.Datasource) { d.Type = "prometheus" })
	for name, response := range map[string]signals.ConfigureResponse{
		"a form":  {Settings: &form},
		"a list":  {List: &signals.DatasourceList{Datasources: []signals.Datasource{saved}}},
		"a saved": {Saved: &saved},
		"a test": testedResult(func(r *signals.TestResult) {
			r.Choices = &signals.TestChoices{Field: "note", More: true}
		}),
	} {
		t.Run(name, func(t *testing.T) {
			var kept signalspb.ConfigureResponse
			decodedByTheOld(t, response.ToProto(), &kept)
			got, err := signals.ConfigureResponseFromProto(&kept)
			require.NoError(t, err)

			want := response
			switch {
			case want.Settings != nil:
				old := *want.Settings
				old.Types = nil
				want.Settings = &old
			case want.List != nil:
				want.List = &signals.DatasourceList{Datasources: []signals.Datasource{datasource(nil)}}
			case want.Saved != nil:
				old := datasource(nil)
				want.Saved = &old
			case want.Test != nil:
				want.Test = &signals.TestResult{OK: true}
			}
			require.Equal(t, want, got)
		})
	}
}

// A new host reads an old plugin's answers as no types, no checks and no sample, and what it sends an old plugin, whose
// form has no types, holds nothing that the old plugin's strict reader does not know.
func TestAnOldPluginIsReadAndWrittenAsBefore(t *testing.T) {
	read := func(response signals.ConfigureResponse) signals.ConfigureResponse {
		var old signalspb.ConfigureResponse
		decodedByTheOld(t, response.ToProto(), &old)
		var now signalspb.ConfigureResponse
		require.NoError(t, proto.Unmarshal(marshal(t, &old), &now))
		require.NoError(t, admit("ConfigureResponse", marshal(t, &now)))
		got, err := signals.ConfigureResponseFromProto(&now)
		require.NoError(t, err)
		return got
	}
	form := typedForm()
	require.Empty(t, read(signals.ConfigureResponse{Settings: &form}).Settings.Types)
	tested := read(testedResult(nil))
	require.Empty(t, tested.Test.Checks)
	require.Nil(t, tested.Test.Sample)
	require.NoError(t, tested.Validate(unsavedTest()))

	for _, request := range []signals.ConfigureRequest{unsavedTest(), saveOf(datasource(nil))} {
		old := dynamicpb.NewMessage(oldSignals(t).Messages().ByName("ConfigureRequest"))
		require.NoError(t, proto.Unmarshal(marshal(t, request.ToProto()), old))
		var unknown []byte
		old.Range(func(_ protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			if m, ok := v.Interface().(protoreflect.Message); ok {
				unknown = append(unknown, m.GetUnknown()...)
			}
			return true
		})
		require.Empty(t, unknown)
	}
}

func saveOf(d signals.Datasource) signals.ConfigureRequest {
	return configureWith(func(r *signals.ConfigureRequest) { r.Save = &d })
}

// A datasource whose type the form no longer has is listed with no type, and the answer stays.
func TestATypeThatTheFormNoLongerHasIsForgotten(t *testing.T) {
	listed := []signals.Datasource{
		datasource(func(d *signals.Datasource) { d.Type = "prometheus" }),
		datasource(func(d *signals.Datasource) { d.ID, d.Type = "d2", "gone" }),
	}
	got, err := typedForm().Conform(signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: listed}})
	require.NoError(t, err)
	require.Equal(t, "prometheus", got.List.Datasources[0].Type)
	require.Empty(t, got.List.Datasources[1].Type)
	require.Equal(t, "gone", listed[1].Type, "the answer given is not changed")
}

// What a later version adds to a closed list is left out of what is read, and the rest of the answer stays.
func TestWhatALaterPluginAddsIsLeftOut(t *testing.T) {
	form := typedForm()
	form.Types[0].Kinds = []signals.Kind{signals.KindSeries, ""}
	read := signals.ConfigureResponse{Settings: &form}.Redacted()
	require.Equal(t, []signals.Kind{signals.KindSeries}, read.Settings.Types[0].Kinds)
	require.Equal(t, []signals.Kind{signals.KindSeries, ""}, form.Types[0].Kinds, "the answer given is not changed")

	tested := testedResult(func(r *signals.TestResult) {
		r.Checks = append(r.Checks, signals.TestCheck{Result: signals.CheckPassed})
		r.Sample.Unit = "later"
	}).Redacted()
	require.Len(t, tested.Test.Checks, 3)
	require.Nil(t, tested.Test.Sample)
	require.NoError(t, tested.Validate(unsavedTest()))
}

func TestFoundSourcesAreNamesOnly(t *testing.T) {
	found := func(change func(*signals.FoundSource)) signals.FoundSources {
		s := signals.FoundSource{
			Type: "prometheus", Name: "prometheus-server", Where: "Service monitoring/prometheus-server",
			Address: "https://prometheus.example.com/prom",
		}
		if change != nil {
			change(&s)
		}
		return signals.FoundSources{Sources: []signals.FoundSource{s}}
	}
	require.NoError(t, found(nil).Validate())
	require.NoError(t, found(func(s *signals.FoundSource) { s.Address, s.Where = "", "" }).Validate())
	for name, change := range map[string]func(*signals.FoundSource){
		"no type":                   func(s *signals.FoundSource) { s.Type = "" },
		"no name":                   func(s *signals.FoundSource) { s.Name = "" },
		"a control character":       func(s *signals.FoundSource) { s.Where = "a\tb" },
		"an address with a user":    func(s *signals.FoundSource) { s.Address = "https://u@m" },
		"an address with a query":   func(s *signals.FoundSource) { s.Address = "https://m?token=1" },
		"an address that is no URL": func(s *signals.FoundSource) { s.Address = "monitoring/prometheus:9090" },
	} {
		t.Run(name, func(t *testing.T) {
			requireRule(t, found(change).Validate(), signals.RuleSetting)
		})
	}
	many := signals.FoundSources{Sources: make([]signals.FoundSource, signals.MaxFoundSourcesSent+1)}
	for i := range many.Sources {
		many.Sources[i] = signals.FoundSource{Type: "prometheus", Name: strconv.Itoa(i)}
	}
	requireRule(t, many.Validate(), signals.RuleSetting)
}

// What a source is known by, where it is reached from and what kind of object it was found as come through the wire.
func TestWhatIsKnownOfAFoundSourceComesThroughTheWire(t *testing.T) {
	found := signals.FoundSources{
		Sources: []signals.FoundSource{
			{
				Type: "prometheus", Name: "prometheus", ID: "0e8a7c1d-4b52-4a49-9d33-4c5f9e2a1b07", Reach: signals.ReachInside,
				ObjectKind: "Service", Where: "Service monitoring/prometheus",
			},
			{Type: "grafana", Name: "grafana", ID: strings.Repeat("a", signals.MaxFoundIDBytes), Reach: signals.ReachOutside},
			{Type: "grafana", Name: "other"},
		},
		ReadKinds: []string{"Service", "Ingress"},
	}
	require.NoError(t, found.Validate())

	got, err := signals.FoundSourcesFromProto(found.ToProto())

	require.NoError(t, err)
	require.Equal(t, found, got)
	require.Equal(t, found, got.Cleaned())

	later := found.ToProto()
	later.Sources[0].Reach = 99
	got, err = signals.FoundSourcesFromProto(later)
	require.NoError(t, err)
	require.Equal(t, signals.ReachUnknown, got.Sources[0].Reach, "a later word says nothing here")
}

// What a source may be said without is dropped by itself where it breaks a rule: the source is said all the same.
func TestAFactOfAFoundSourceThatBreaksARuleIsDroppedAlone(t *testing.T) {
	over := func(limit int) string { return strings.Repeat("a", limit+1) }
	for name, change := range map[string]func(*signals.FoundSource){
		"an id over the cap":               func(s *signals.FoundSource) { s.ID = over(signals.MaxFoundIDBytes) },
		"an id with a control character":   func(s *signals.FoundSource) { s.ID = "a\nb" },
		"an id that is a token":            func(s *signals.FoundSource) { s.ID = "ghp_" + strings.Repeat("A1b2", 9) },
		"a reach that is none":             func(s *signals.FoundSource) { s.Reach = "sideways" },
		"a kind that was not said as read": func(s *signals.FoundSource) { s.ObjectKind = "Ingress" },
		"a read kind over the cap":         func(s *signals.FoundSource) { s.ObjectKind = over(signals.MaxSettingNameBytes) },
	} {
		t.Run(name, func(t *testing.T) {
			kept := signals.FoundSource{Type: "prometheus", Name: "kept", Where: "Service monitoring/prometheus"}
			bad := kept
			change(&bad)
			read := []string{"Service"}
			found := signals.FoundSources{Sources: []signals.FoundSource{bad}, ReadKinds: read}

			requireRule(t, found.Validate(), signals.RuleSetting)
			require.Equal(t, signals.FoundSources{Sources: []signals.FoundSource{kept}, ReadKinds: read}, found.Cleaned())
		})
	}
}

// The ids that clouds give are kept as they are.
func TestTheIDsOfCloudsAreIDs(t *testing.T) {
	for _, id := range []string{
		"0e8a7c1d-4b52-4a49-9d33-4c5f9e2a1b07",
		"arn:aws:elasticloadbalancing:us-east-1:123456789012:loadbalancer/app/prometheus/50dc6c495c0c9188",
		"/subscriptions/0e8a7c1d-4b52-4a49-9d33-4c5f9e2a1b07/resourceGroups/observability/providers/Microsoft.Monitor" +
			"/accounts/metrics",
		strings.Repeat("a", signals.MaxFoundIDBytes),
	} {
		found := signals.FoundSources{Sources: []signals.FoundSource{{Type: "prometheus", Name: "n", ID: id}}}
		require.NoError(t, found.Validate(), id)
		require.Equal(t, id, found.Cleaned().Sources[0].ID)
	}
}

// What was read is never cut to nothing by a kind that is none: a host would take the answer to be all that is known,
// and forget what it holds of the kind.
func TestAReadKindThatIsNoneRefusesTheAnswer(t *testing.T) {
	for name, kind := range map[string]string{
		"empty": "", "a control character": "a\tb",
		"over the cap": strings.Repeat("a", signals.MaxSettingNameBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			found := signals.FoundSources{ReadKinds: []string{kind}}

			require.Equal(t, found, found.Cleaned())
			requireRule(t, found.Cleaned().Validate(), signals.RuleSetting)
		})
	}

	// More kinds than the cap are cut: a kind that is not said is one that a host goes on holding what it has of.
	var kinds []string
	for i := range signals.MaxFoundKinds + 2 {
		kinds = append(kinds, "Kind"+strconv.Itoa(i))
	}
	cleaned := signals.FoundSources{ReadKinds: kinds}.Cleaned()
	require.NoError(t, cleaned.Validate())
	require.Equal(t, kinds[:signals.MaxFoundKinds], cleaned.ReadKinds)
}

func TestATypeThatNoDatasourceCouldSayIsNotOne(t *testing.T) {
	form := typedForm()
	form.Types[0].ID = "npm_private_registry"
	requireRule(t, form.Validate(), signals.RuleSetting)
	require.Len(t, signals.ConfigureResponse{Settings: &form}.Redacted().Settings.Types, 1)
}

// A type that needs a sign-in, read from a form with no slot, is not read as one that needs none.
func TestATypeWhoseSignInCannotBeHadIsLeftOut(t *testing.T) {
	form := typedForm()
	form.CredentialSlots = nil
	form.Types[0].SignInRequired, form.Types[1].TriesSignIn = true, false
	read := signals.ConfigureResponse{Settings: &form}.Redacted().Settings.Types
	require.Len(t, read, 1)
	require.Equal(t, "grafana_cloud", read[0].ID)
}

// A host that was built before reasons reads the rest of a step of a new plugin. What it keeps of it is what a plugin
// that was built before them sends, which a new host reads with no reason.
func TestAStepOfEitherSideOfTheReasonsIsRead(t *testing.T) {
	sent := signals.ConfigureResponse{Test: &signals.TestResult{
		Issues: []signals.SettingIssue{{Code: signals.IssueUnreachable}},
		Checks: []signals.TestCheck{{
			Step: signals.CheckAnswered, Result: signals.CheckFailed, Milliseconds: 7, Reason: signals.ReasonTooSlow,
		}},
	}}
	before := without(t, map[string][]string{"TestCheck": {"reason"}})
	old := dynamicpb.NewMessage(before.Messages().ByName("ConfigureResponse"))
	require.NoError(t, proto.Unmarshal(marshal(t, sent.ToProto()), old))
	field := func(m protoreflect.Message, name protoreflect.Name) protoreflect.Value {
		return m.Get(m.Descriptor().Fields().ByName(name))
	}
	check := field(field(old, "test").Message(), "checks").List().Get(0).Message()
	require.Nil(t, check.Descriptor().Fields().ByName("reason"))
	require.Equal(t, int64(7), field(check, "milliseconds").Int())

	// Without the member that it does not know, which it keeps as it came and a plugin of its time never writes.
	check.SetUnknown(nil)
	var read signalspb.ConfigureResponse
	require.NoError(t, proto.Unmarshal(marshal(t, old), &read))
	got, err := signals.ConfigureResponseFromProto(&read)
	require.NoError(t, err)
	sent.Test.Checks[0].Reason = ""
	require.Equal(t, sent, got)
}
