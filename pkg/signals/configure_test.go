package signals_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func configureWith(change func(*signals.ConfigureRequest)) signals.ConfigureRequest {
	r := signals.ConfigureRequest{Connection: "prod", Deadline: 5 * time.Second}
	change(&r)
	return r
}

func datasource(change func(*signals.Datasource)) signals.Datasource {
	d := signals.Datasource{
		ID: "d1", Name: "Production", Values: []signals.SettingValue{{Name: "url", Value: "https://m"}},
	}
	if change != nil {
		change(&d)
	}
	return d
}

func discovery(change func(*signals.DiscoverRequest)) signals.ConfigureRequest {
	d := signals.DiscoverRequest{Metric: "up", Label: "pod", From: 1, To: 2, Limit: 100}
	change(&d)
	return configureWith(func(r *signals.ConfigureRequest) { r.Discover = &d })
}

func preview(change func(*signals.PreviewRequest)) signals.ConfigureRequest {
	p := signals.PreviewRequest{
		Recipe: validRecipe(), Subject: subject(0),
		Window: signals.ReadWindow{Current: &signals.CurrentRead{At: testStart}},
	}
	change(&p)
	return configureWith(func(r *signals.ConfigureRequest) { r.Preview = &p })
}

func TestConfigureRequestHoldsExactlyOneOperation(t *testing.T) {
	d := datasource(nil)
	ops := map[string]func(*signals.ConfigureRequest){
		"settings": func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} },
		"list":     func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} },
		"save":     func(r *signals.ConfigureRequest) { r.Save = &d },
		"delete":   func(r *signals.ConfigureRequest) { r.Delete = &signals.DeleteDatasource{ID: "d1"} },
		"test":     func(r *signals.ConfigureRequest) { r.Test = &d },
		"discover": func(r *signals.ConfigureRequest) { *r = discovery(func(*signals.DiscoverRequest) {}) },
		"preview":  func(r *signals.ConfigureRequest) { *r = preview(func(*signals.PreviewRequest) {}) },
	}
	for name, set := range ops {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, configureWith(set).Validate())
			both := configureWith(set)
			if both.Settings == nil {
				both.Settings = &signals.ReadSettings{}
			} else {
				both.List = &signals.ListDatasources{}
			}
			requireRule(t, both.Validate(), signals.RuleRequest)
		})
	}
	requireRule(t, configureWith(func(*signals.ConfigureRequest) {}).Validate(), signals.RuleRequest)
	list := func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} }
	bad := configureWith(list)
	bad.Connection = ""
	requireRule(t, bad.Validate(), signals.RuleRequest)
	for _, deadline := range []time.Duration{0, -1, signals.MaxDeadline + 1} {
		bad = configureWith(list)
		bad.Deadline = deadline
		requireRule(t, bad.Validate(), signals.RuleDuration)
	}
	requireRule(t, configureWith(func(r *signals.ConfigureRequest) {
		r.Delete = &signals.DeleteDatasource{}
	}).Validate(), signals.RuleRequest)
	unnamed := datasource(func(d *signals.Datasource) { d.Name = "" })
	requireRule(t, configureWith(func(r *signals.ConfigureRequest) { r.Save = &unnamed }).Validate(), signals.RuleSetting)
}

// The bounds of the finite discovery of the metric package: exact matchers, a limit from one to a hundred, at most 32
// matchers and a span that goes forward.
func TestDiscoverKeepsTheFiniteBounds(t *testing.T) {
	matchers := func(n int) []signals.Label {
		out := make([]signals.Label, n)
		for i := range out {
			out[i] = signals.Label{Key: "k" + strconv.Itoa(i), Value: "v"}
		}
		return out
	}
	require.NoError(t, discovery(func(d *signals.DiscoverRequest) { d.Matchers = matchers(32) }).Validate())
	require.NoError(t, discovery(func(d *signals.DiscoverRequest) { d.Limit, d.From, d.To = 1, 7, 7 }).Validate())
	for name, change := range map[string]func(*signals.DiscoverRequest){
		"a limit of zero":          func(d *signals.DiscoverRequest) { d.Limit = 0 },
		"a limit of 101":           func(d *signals.DiscoverRequest) { d.Limit = 101 },
		"33 matchers":              func(d *signals.DiscoverRequest) { d.Matchers = matchers(33) },
		"a span that ends first":   func(d *signals.DiscoverRequest) { d.From, d.To = 2, 1 },
		"a time beyond the window": func(d *signals.DiscoverRequest) { d.To = signals.MaxSafeInt + 1 },
		"no metric":                func(d *signals.DiscoverRequest) { d.Metric = "" },
		"no label":                 func(d *signals.DiscoverRequest) { d.Label = "" },
		"a matcher with no key":    func(d *signals.DiscoverRequest) { d.Matchers = []signals.Label{{Value: "v"}} },
		"a repeated matcher":       func(d *signals.DiscoverRequest) { d.Matchers = append(matchers(1), matchers(1)...) },
		"a control character":      func(d *signals.DiscoverRequest) { d.Metric = "up\n" },
		"a matcher value over a KiB": func(d *signals.DiscoverRequest) {
			d.Matchers = []signals.Label{{Key: "k", Value: strings.Repeat("v", 1025)}}
		},
	} {
		t.Run(name, func(t *testing.T) { requireRule(t, discovery(change).Validate(), signals.RuleRequest) })
	}
}

func TestAPreviewIsHeldToTheQueryCaps(t *testing.T) {
	require.NoError(t, preview(func(*signals.PreviewRequest) {}).Validate())
	other := subject(0)
	other.Subject.Route.Connection = "staging"
	for name, tc := range map[string]struct {
		change func(*signals.PreviewRequest)
		rule   signals.Rule
	}{
		"a subject of another connection": {func(p *signals.PreviewRequest) { p.Subject = other }, signals.RuleSubjectEntry},
		"an expression over its cap": {func(p *signals.PreviewRequest) {
			p.Recipe.Expression = strings.Repeat("x", signals.MaxRecipeExpressionBytes+1)
		}, signals.RuleRecipe},
		"no recipe": {func(p *signals.PreviewRequest) { p.Recipe = signals.Recipe{} }, signals.RuleRecipe},
		"a range of too many points": {func(p *signals.PreviewRequest) {
			p.Window = signals.ReadWindow{Range: &signals.Window{From: 0, To: signals.MaxPoints, Step: 1}}
		}, signals.RuleWindow},
		"no window": {func(p *signals.PreviewRequest) { p.Window = signals.ReadWindow{} }, signals.RuleWindow},
	} {
		t.Run(name, func(t *testing.T) { requireRule(t, preview(tc.change).Validate(), tc.rule) })
	}

	request := preview(func(*signals.PreviewRequest) {})
	frames := func(n int) signals.ConfigureResponse {
		out := make([]signals.Frame, n)
		for i := range out {
			out[i] = signals.NoData(signals.KindSeries, signals.StatusMissing, "")
		}
		return signals.ConfigureResponse{Preview: &signals.QueryResponse{Frames: out}}
	}
	require.NoError(t, frames(signals.MaxPreviewFrames).Validate(request))
	requireRule(t, frames(signals.MaxPreviewFrames+1).Validate(request), signals.RuleSize)
	paged := frames(1)
	paged.Preview.NextCursor = "more"
	requireRule(t, paged.Validate(request), signals.RuleCursor)
}

func testForm() signals.Form {
	return signals.Form{
		Fields: []signals.SettingField{
			{Name: "url", Display: "URL", Type: signals.SettingURL, Required: true},
			{Name: "org", Display: "Organisation", Type: signals.SettingInteger},
			{Name: "verify", Type: signals.SettingBoolean},
			{Name: "flavor", Type: signals.SettingChoice, Choices: []string{"prometheus", "mimir"}},
			{Name: "tenant", Type: signals.SettingText},
		},
		CredentialSlots: []string{"bearer"},
	}
}

// A secret is a credential slot and never a setting: there is no type of one, and a field that is named as one is
// refused, so that a form that is carried over from one that stored a token fails where it is declared.
func TestAFormHasNoPlaceForASecret(t *testing.T) {
	require.NoError(t, testForm().Validate())
	for _, name := range []string{
		"password", "token", "api_token", "client_secret", "secret", "api_key", "private_key", "credential", "passphrase",
	} {
		f := testForm()
		f.Fields[4].Name = name
		requireRule(t, f.Validate(), signals.RuleSetting)
	}
	for _, name := range []string{"token_url", "secret_name", "key_prefix", "monkey"} {
		f := testForm()
		f.Fields[4].Name = name
		require.NoError(t, f.Validate(), name)
	}
}

func TestAFormIsHeldToItsDeclaration(t *testing.T) {
	for name, change := range map[string]func(*signals.Form){
		"a name that is no name":      func(f *signals.Form) { f.Fields[0].Name = "Url" },
		"a repeated name":             func(f *signals.Form) { f.Fields[1].Name = "url" },
		"an unknown type":             func(f *signals.Form) { f.Fields[0].Type = "secret" },
		"a choice with no choices":    func(f *signals.Form) { f.Fields[3].Choices = nil },
		"choices of another type":     func(f *signals.Form) { f.Fields[4].Choices = []string{"a"} },
		"a repeated choice":           func(f *signals.Form) { f.Fields[3].Choices = []string{"a", "a"} },
		"an empty choice":             func(f *signals.Form) { f.Fields[3].Choices = []string{""} },
		"an escape in a display name": func(f *signals.Form) { f.Fields[0].Display = "URL\x1b[31m" },
		"an empty slot":               func(f *signals.Form) { f.CredentialSlots = []string{""} },
		"a repeated slot":             func(f *signals.Form) { f.CredentialSlots = []string{"a", "a"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := testForm()
			change(&f)
			requireRule(t, f.Validate(), signals.RuleSetting)
		})
	}
}

func TestAValueIsHeldToTheFieldOfTheForm(t *testing.T) {
	values := func(pairs ...string) signals.Datasource {
		d := signals.Datasource{Name: "n"}
		for i := 0; i < len(pairs); i += 2 {
			d.Values = append(d.Values, signals.SettingValue{Name: pairs[i], Value: pairs[i+1]})
		}
		return d
	}
	form := testForm()
	require.NoError(t, form.Check(values(
		"url", "https://metrics.example:9090/prom", "org", "-7", "verify", "false", "flavor", "mimir", "tenant", "a b",
	)))
	require.NoError(t, form.Check(values("url", "http://m", "org", "")), "an empty value of an optional field is not set")

	const canary = "hunter2"
	for name, d := range map[string]signals.Datasource{
		"a name that the form does not have": values("url", "http://m", "bearer_"+canary, canary),
		"no value of a required field":       values("org", "1"),
		"an empty required value":            values("url", ""),
		"a repeated name":                    values("url", "http://m", "url", "http://"+canary),
		"a URL with a password":              values("url", "https://u:"+canary+"@m"),
		"a URL with a user":                  values("url", "https://"+canary+"@m"),
		"a URL with a query":                 values("url", "https://m/?token="+canary),
		"a URL with a bare query":            values("url", "https://m/?"),
		"a URL with a fragment":              values("url", "https://m/#"+canary),
		"a URL with no host":                 values("url", "https:///"+canary),
		"a URL of another scheme":            values("url", "file:///"+canary),
		"a URL that does not parse":          values("url", "http://[::1]"+canary+":x"),
		"a number that is no number":         values("url", "http://m", "org", canary),
		"a number beyond a window's":         values("url", "http://m", "org", "9007199254740992"),
		"a switch that is no switch":         values("url", "http://m", "verify", "TRUE"),
		"a choice that is not offered":       values("url", "http://m", "flavor", canary),
		"a control character":                values("url", "http://m", "tenant", canary+"\n"),
		"a value over its cap":               values("url", "http://m", "tenant", strings.Repeat("x", 2049)),
	} {
		t.Run(name, func(t *testing.T) {
			err := form.Check(d)
			requireRule(t, err, signals.RuleSetting)
			require.NotContains(t, err.Error(), canary, "a refusal holds no text of what it refused")
		})
	}
}

// A reply is held to the form by its names only: the fields that a form requires may have changed since a datasource
// was saved, and a plugin cannot smuggle a value that no field of the form declares.
func TestAReplyIsHeldToTheNamesOfTheForm(t *testing.T) {
	form := testForm()
	old := signals.Datasource{ID: "d1", Name: "Old", Values: []signals.SettingValue{{Name: "org", Value: "x"}}}
	smuggled := signals.Datasource{ID: "d1", Name: "n", Values: []signals.SettingValue{{Name: "bearer", Value: "x"}}}
	require.NoError(t, form.CheckResponse(signals.ConfigureResponse{Saved: &old}))
	require.NoError(t, form.CheckResponse(signals.ConfigureResponse{
		Test: &signals.TestResult{Issues: []signals.SettingIssue{
			{Field: "url", Code: signals.IssueInvalid}, {Code: signals.IssueFailed},
		}},
	}))
	for _, reply := range []signals.ConfigureResponse{
		{Saved: &smuggled},
		{List: &signals.DatasourceList{Datasources: []signals.Datasource{old, smuggled}}},
		{Test: &signals.TestResult{Issues: []signals.SettingIssue{{Field: "bearer", Code: signals.IssueInvalid}}}},
	} {
		requireRule(t, form.CheckResponse(reply), signals.RuleSetting)
	}
}

func TestConfigureResponseAnswersTheOperationOfItsRequest(t *testing.T) {
	d := datasource(nil)
	form := testForm()
	save := configureWith(func(r *signals.ConfigureRequest) { r.Save = &d })
	list := configureWith(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} })
	test := configureWith(func(r *signals.ConfigureRequest) { r.Test = &d })
	discover := discovery(func(r *signals.DiscoverRequest) { r.Limit = 2 })

	require.NoError(t, signals.ConfigureResponse{Saved: &d}.Validate(save))
	require.NoError(t, signals.ConfigureResponse{List: &signals.DatasourceList{}}.Validate(list))
	require.NoError(t, signals.ConfigureResponse{Test: &signals.TestResult{OK: true}}.Validate(test))
	require.NoError(t, signals.ConfigureResponse{Discover: &signals.DiscoverResult{Values: []string{"a", "b"}}}.
		Validate(discover))

	renamed := datasource(func(d *signals.Datasource) { d.ID = "d2" })
	unnamed := datasource(func(d *signals.Datasource) { d.ID = "" })
	listed := func(datasources ...signals.Datasource) signals.ConfigureResponse {
		return signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: datasources}}
	}
	found := func(values ...string) signals.ConfigureResponse {
		return signals.ConfigureResponse{Discover: &signals.DiscoverResult{Values: values}}
	}
	for name, tc := range map[string]struct {
		request signals.ConfigureRequest
		reply   signals.ConfigureResponse
		rule    signals.Rule
	}{
		"nothing":           {save, signals.ConfigureResponse{}, signals.RuleRequest},
		"another operation": {save, signals.ConfigureResponse{Settings: &form}, signals.RuleRequest},
		"two results":       {save, signals.ConfigureResponse{Saved: &d, Settings: &form}, signals.RuleRequest},
		"saved under another id": {
			save, signals.ConfigureResponse{Saved: &renamed}, signals.RuleSetting,
		},
		"a datasource with no id": {list, listed(unnamed), signals.RuleSetting},
		"a repeated id":           {list, listed(d, d), signals.RuleSetting},
		"passed with an issue": {test, signals.ConfigureResponse{Test: &signals.TestResult{
			OK: true, Issues: []signals.SettingIssue{{Code: signals.IssueFailed}},
		}}, signals.RuleSetting},
		"an issue with no code": {test, signals.ConfigureResponse{Test: &signals.TestResult{
			Issues: []signals.SettingIssue{{}},
		}}, signals.RuleEnum},
		"more values than asked": {discover, found("a", "b", "c"), signals.RuleRows},
		"a value with an escape": {discover, found("\x1b"), signals.RuleStringBytes},
	} {
		t.Run(name, func(t *testing.T) { requireRule(t, tc.reply.Validate(tc.request), tc.rule) })
	}
}

// listOf checks a reply of n datasources whose texts come to size bytes each.
func listOf(n, size int) error {
	out := make([]signals.Datasource, n)
	for i := range out {
		id := "d" + strconv.Itoa(1000+i)
		out[i] = signals.Datasource{ID: id, Name: "n"}
		left := size - len(id) - 1
		for v := 0; left > 0; v++ {
			name := "f" + strconv.Itoa(100+v)
			take := min(left-len(name), signals.MaxSettingValueBytes)
			out[i].Values = append(out[i].Values, signals.SettingValue{Name: name, Value: strings.Repeat("x", take)})
			left -= len(name) + take
		}
	}
	return signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: out}}.Validate(
		configureWith(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} }))
}

// capRows maps each constant of configure_limits.go to a check of a value that is over it by the number given.
func capRows() map[string]func(over int) error {
	save := func(change func(*signals.Datasource)) error {
		d := datasource(change)
		return configureWith(func(r *signals.ConfigureRequest) { r.Save = &d }).Validate()
	}
	form := func(change func(*signals.Form)) error {
		f := testForm()
		change(&f)
		return f.Validate()
	}
	fields := func(n int) []signals.SettingField {
		out := make([]signals.SettingField, n)
		for i := range out {
			out[i] = signals.SettingField{Name: "f" + strconv.Itoa(i), Type: signals.SettingText}
		}
		return out
	}
	values := func(n int, value string) []signals.SettingValue {
		out := make([]signals.SettingValue, n)
		for i := range out {
			out[i] = signals.SettingValue{Name: "f" + strconv.Itoa(i), Value: value}
		}
		return out
	}
	a := func(n int) string { return strings.Repeat("a", n) }
	return map[string]func(over int) error{
		"MaxSettingFields": func(over int) error {
			return form(func(f *signals.Form) { f.Fields = fields(signals.MaxSettingFields + over) })
		},
		"MaxSettingNameBytes": func(over int) error {
			return form(func(f *signals.Form) { f.Fields[0].Name = a(signals.MaxSettingNameBytes + over) })
		},
		"MaxSettingHelpBytes": func(over int) error {
			return form(func(f *signals.Form) { f.Fields[0].Help = a(signals.MaxSettingHelpBytes + over) })
		},
		"MaxSettingChoices": func(over int) error {
			return form(func(f *signals.Form) {
				f.Fields[3].Choices = nil
				for i := range signals.MaxSettingChoices + over {
					f.Fields[3].Choices = append(f.Fields[3].Choices, strconv.Itoa(i))
				}
			})
		},
		"MaxSettingChoiceBytes": func(over int) error {
			return form(func(f *signals.Form) { f.Fields[3].Choices = []string{a(signals.MaxSettingChoiceBytes + over)} })
		},
		"MaxSettingValueBytes": func(over int) error {
			return save(func(d *signals.Datasource) { d.Values = values(1, a(signals.MaxSettingValueBytes+over)) })
		},
		"MaxCredentialSlots": func(over int) error {
			return form(func(f *signals.Form) {
				f.CredentialSlots = nil
				for i := range signals.MaxCredentialSlots + over {
					f.CredentialSlots = append(f.CredentialSlots, strconv.Itoa(i))
				}
			})
		},
		"MaxDatasources": func(over int) error { return listOf(signals.MaxDatasources+over, 16) },
		"MaxDatasourceIDBytes": func(over int) error {
			return save(func(d *signals.Datasource) { d.ID = a(signals.MaxDatasourceIDBytes + over) })
		},
		"MaxDatasourceBytes": func(over int) error { return listOf(1, signals.MaxDatasourceBytes+over) },
		"MaxDatasourceListBytes": func(over int) error {
			each := signals.MaxDatasourceListBytes / 32
			return listOf(32+over, each)
		},
		"MaxDiscoveryValues": func(over int) error {
			r := discovery(func(*signals.DiscoverRequest) {})
			out := make([]string, signals.MaxDiscoveryValues+over)
			return signals.ConfigureResponse{Discover: &signals.DiscoverResult{Values: out}}.Validate(r)
		},
		"MaxDiscoveryMatchers": func(over int) error {
			return discovery(func(d *signals.DiscoverRequest) {
				for i := range signals.MaxDiscoveryMatchers + over {
					d.Matchers = append(d.Matchers, signals.Label{Key: strconv.Itoa(i)})
				}
			}).Validate()
		},
		"MaxMetricNameBytes": func(over int) error {
			return discovery(func(d *signals.DiscoverRequest) { d.Metric = a(signals.MaxMetricNameBytes + over) }).Validate()
		},
		// TestAPreviewIsHeldToTheQueryCaps holds it too.
		"MaxPreviewFrames": func(over int) error {
			frames := make([]signals.Frame, signals.MaxPreviewFrames+over)
			for i := range frames {
				frames[i] = signals.NoData(signals.KindSeries, signals.StatusMissing, "")
			}
			return signals.ConfigureResponse{Preview: &signals.QueryResponse{Frames: frames}}.Validate(
				preview(func(*signals.PreviewRequest) {}))
		},
	}
}

// Every constant of configure_limits.go is a row of capRows: a value at the cap is accepted and one over it is refused.
func TestEveryConfigureCapHasARow(t *testing.T) {
	rows := capRows()
	file, err := parser.ParseFile(token.NewFileSet(), "configure_limits.go", nil, 0)
	require.NoError(t, err)
	var constants []string
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.CONST {
			for _, spec := range gen.Specs {
				values, isValue := spec.(*ast.ValueSpec)
				require.True(t, isValue)
				constants = append(constants, values.Names[0].Name)
			}
		}
	}
	require.Len(t, rows, len(constants))
	for _, name := range constants {
		require.Contains(t, rows, name)
		t.Run(name, func(t *testing.T) {
			require.NoError(t, rows[name](0), "a value at the cap")
			require.Error(t, rows[name](1), "a value over the cap")
		})
	}
}

// No message of Configure has a field that holds a secret, and no type of a setting is one. The one name that says
// credential is the list of the names of the slots.
func TestNoConfigureMessageCarriesASecret(t *testing.T) {
	file := signalspb.File_proto_v1_signals_signals_proto
	seen := map[protoreflect.FullName]bool{}
	var walk func(m protoreflect.MessageDescriptor)
	walk = func(m protoreflect.MessageDescriptor) {
		if seen[m.FullName()] {
			return
		}
		seen[m.FullName()] = true
		for i := range m.Fields().Len() {
			f := m.Fields().Get(i)
			name := string(f.Name())
			if m.ParentFile() == file && name != "credential_slots" {
				for _, word := range []string{"secret", "password", "token", "credential", "private"} {
					require.NotContains(t, name, word, "%s.%s", m.FullName(), name)
				}
			}
			if f.Message() != nil {
				walk(f.Message())
			}
		}
	}
	walk(file.Messages().ByName("ConfigureRequest"))
	walk(file.Messages().ByName("ConfigureResponse"))
	require.Contains(t, seen, protoreflect.FullName("omniview.sdk.signals.v1.SettingsForm"), "the walk reaches the form")
	types := file.Enums().ByName("SettingType").Values()
	require.Equal(t, len(signals.SettingTypes())+1, types.Len())
	for i := range types.Len() {
		require.NotContains(t, string(types.Get(i).Name()), "SECRET")
	}
}
