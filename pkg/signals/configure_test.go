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
	"google.golang.org/protobuf/proto"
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
		CredentialSlots: []signals.CredentialSlot{{Name: "bearer", Origins: []string{"https://metrics.example"}}},
	}
}

// A secret is a credential slot and never a setting: there is no type of one, and a field that is named as one is
// refused, so that a form that is carried over from one that stored a token fails where it is declared. The names are
// those that the resource history rules take for a credential.
func TestAFormHasNoPlaceForASecret(t *testing.T) {
	require.NoError(t, testForm().Validate())
	for _, name := range []string{
		"password", "token", "api_token", "client_secret", "secret", "api_key", "private_key", "credential", "passphrase",
		"token_url", "secret_name", "bearer_header", "basicauth", "access_key_id", "connection_string",
	} {
		f := testForm()
		f.Fields[4].Name = name
		requireRule(t, f.Validate(), signals.RuleSetting)
	}
	for _, name := range []string{"key_prefix", "monkey", "tenant_id"} {
		f := testForm()
		f.Fields[4].Name = name
		require.NoError(t, f.Validate(), name)
	}
}

// Values that look like a credential are refused where they are saved, tested and answered, whatever the field is
// named, and no refusal holds a byte of one.
func TestAValueThatIsACredentialIsRefusedBothWays(t *testing.T) {
	const canary = "hunter2hunter2hunter2"
	for name, value := range map[string]string{
		"a JSON web token":     "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIx." + canary,
		"a bearer credential":  "Bearer " + canary,
		"an AWS key id":        "AKIAIOSFODNN7EXAMPLE",
		"a temporary key id":   "ASIAIOSFODNN7EXAMPLE",
		"PEM armor":            "-----BEGIN PRIVATE KEY----- " + canary,
		"a vendor token":       "ghp_" + canary,
		"an assignment":        "host=m;token=" + canary,
		"a URL with a user":    "https://u:" + canary + "@m",
		"a URL with a query":   "https://m/?k=" + canary,
		"a URL with a part":    "https://m/#" + canary,
		"a URL with no scheme": "postgres://u:" + canary + "@m",
	} {
		t.Run(name, func(t *testing.T) {
			held := func(d signals.Datasource) {
				save := configureWith(func(r *signals.ConfigureRequest) { r.Save = &d })
				try := configureWith(func(r *signals.ConfigureRequest) { r.Test = &d })
				list := configureWith(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} })
				for _, err := range []error{
					save.Validate(), try.Validate(),
					signals.ConfigureResponse{Saved: &d}.Validate(save),
					signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: []signals.Datasource{d}}}.
						Validate(list),
				} {
					requireRule(t, err, signals.RuleSetting)
					require.NotContains(t, err.Error(), canary)
					require.NotContains(t, err.Error(), value)
				}
			}
			held(datasource(func(d *signals.Datasource) { d.Values[0] = signals.SettingValue{Name: "tenant", Value: value} }))
			held(datasource(func(d *signals.Datasource) { d.Name = value }))
			choice := testForm()
			choice.Fields[3].Choices = []string{value}
			requireRule(t, choice.Validate(), signals.RuleSetting)
		})
	}
	named := datasource(func(d *signals.Datasource) { d.Values[0].Name = "api_token" })
	requireRule(t, configureWith(func(r *signals.ConfigureRequest) { r.Save = &named }).Validate(), signals.RuleSetting)
}

// The host makes the id of a datasource, so that a save that is sent again replaces the datasource and never makes a
// second.
func TestASaveHasTheIDThatTheHostMade(t *testing.T) {
	d := datasource(func(d *signals.Datasource) { d.ID = "" })
	requireRule(t, configureWith(func(r *signals.ConfigureRequest) { r.Save = &d }).Validate(), signals.RuleSetting)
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
		"an empty slot":               func(f *signals.Form) { f.CredentialSlots = []signals.CredentialSlot{{}} },
		"a repeated slot": func(f *signals.Form) {
			f.CredentialSlots = []signals.CredentialSlot{{Name: "a"}, {Name: "a"}}
		},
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
// was saved. A value of a setting that the form no longer has is left out and counted, so that a form that loses a
// field does not lose the list.
func TestAReplyIsHeldToTheNamesOfTheForm(t *testing.T) {
	form := testForm()
	old := signals.Datasource{ID: "d1", Name: "Old", Values: []signals.SettingValue{
		{Name: "org", Value: "x"}, {Name: "removed", Value: "y"},
	}}
	kept := signals.Datasource{ID: "d1", Name: "Old", Values: []signals.SettingValue{{Name: "org", Value: "x"}}}
	got, err := form.Conform(signals.ConfigureResponse{Saved: &old})
	require.NoError(t, err)
	require.Equal(t, signals.ConfigureResponse{Saved: &kept, DroppedValues: 1}, got)
	got, err = form.Conform(signals.ConfigureResponse{List: &signals.DatasourceList{
		Datasources: []signals.Datasource{old, kept, old},
	}})
	require.NoError(t, err)
	require.Equal(t, []signals.Datasource{kept, kept, kept}, got.List.Datasources)
	require.Equal(t, 2, got.DroppedValues)
	require.Len(t, old.Values, 2, "the answer that is given is not changed")

	_, err = form.Conform(signals.ConfigureResponse{Test: &signals.TestResult{Issues: []signals.SettingIssue{
		{Field: "url", Code: signals.IssueInvalid}, {Code: signals.IssueFailed},
	}}})
	require.NoError(t, err)
	_, err = form.Conform(signals.ConfigureResponse{Test: &signals.TestResult{
		Issues: []signals.SettingIssue{{Field: "removed", Code: signals.IssueInvalid}},
	}})
	requireRule(t, err, signals.RuleSetting)
}

// A value that looks like a credential in what is read, a false positive or one that was saved before the rules grew,
// is left out and counted: it does not lock the person out of every datasource of the connection.
func TestASecretThatIsReadIsDroppedAndCounted(t *testing.T) {
	held := func(id, name string, values ...signals.SettingValue) signals.Datasource {
		return signals.Datasource{ID: id, Name: name, Values: values}
	}
	org := signals.SettingValue{Name: "org", Value: "1"}
	leaked := signals.SettingValue{Name: "tenant", Value: "Bearer 0123456789abcdef"}
	named := signals.SettingValue{Name: "api_token", Value: "x"}
	queried := signals.SettingValue{Name: "url", Value: "https://m/?k=1"}
	list := configureWith(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} })
	given := []signals.Datasource{
		held("d1", "One", org, leaked, named, queried), held("d2", "password=hunter2", org), held("d3", "Three", org),
	}
	reply := signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: given}, DroppedValues: 2}

	got := reply.Redacted()
	require.Equal(t, []signals.Datasource{held("d1", "One", org), held("d2", "d2", org), held("d3", "Three", org)},
		got.List.Datasources, "a name that is dropped is the id in its place")
	require.Equal(t, 6, got.DroppedValues)
	require.NoError(t, got.Validate(list))
	require.Len(t, given[0].Values, 4, "the answer that is given is not changed")

	d := held("d1", "One", org, leaked)
	saved := signals.ConfigureResponse{Saved: &d}.Redacted()
	require.Equal(t, held("d1", "One", org), *saved.Saved)
	require.Equal(t, 1, saved.DroppedValues)

	conformed, err := testForm().Conform(signals.ConfigureResponse{Saved: &d})
	require.NoError(t, err)
	require.Equal(t, saved, conformed)
}

func TestAUsedSlotIsOneOfTheForm(t *testing.T) {
	d := datasource(func(d *signals.Datasource) { d.CredentialSlot = "bearer" })
	require.NoError(t, testForm().Check(d))
	d.CredentialSlot = "other"
	requireRule(t, testForm().Check(d), signals.RuleSetting)
}

// A test of values that are not saved ran with no credential, and its answer says only what that can say.
func TestATestOfUnsavedValuesSaysOnlyReachedOrNot(t *testing.T) {
	d := datasource(nil)
	unsaved := configureWith(func(r *signals.ConfigureRequest) { r.Test = &d })
	saved := configureWith(func(r *signals.ConfigureRequest) { r.Test = &signals.Datasource{ID: "d1"} })
	for _, code := range signals.SettingIssueCodes() {
		response := signals.ConfigureResponse{Test: &signals.TestResult{Issues: []signals.SettingIssue{{Code: code}}}}
		require.NoError(t, response.Validate(saved), code)
		if code == signals.IssueUnreachable || code == signals.IssueInvalid {
			require.NoError(t, response.Validate(unsaved), code)
		} else {
			requireRule(t, response.Validate(unsaved), signals.RuleSetting)
		}
	}
}

// A preview reads the subject of its request through its connection, and no frame of an answer is of another.
func TestAPreviewIsOfItsConnectionAndSubject(t *testing.T) {
	request := preview(func(p *signals.PreviewRequest) { p.Subject = subject(0) })
	frame := func(connection string, of signals.QuerySubject) signals.ConfigureResponse {
		b := signals.NewNumeric(signals.NumericSpec{
			Source: signals.Source{PluginID: testPlugin, ConnectionID: connection, Native: true}, Signal: "cpu",
		})
		n, err := b.AddSubject(of.PluginID, of.Subject)
		require.NoError(t, err)
		b.Value(n, 1, testStart)
		f, err := b.Frame()
		return signals.ConfigureResponse{Preview: &signals.QueryResponse{Frames: []signals.Frame{mustFrame(t, f, err)}}}
	}
	require.NoError(t, frame("prod", subject(0)).Validate(request))
	requireRule(t, frame("", subject(0)).Validate(request), signals.RuleSource)
	requireRule(t, frame("staging", subject(0)).Validate(request), signals.RuleSource)
	requireRule(t, frame("prod", subject(1)).Validate(request), signals.RuleSubjectEntry)
	other := subject(0)
	other.PluginID = "another-plugin"
	requireRule(t, frame("prod", other).Validate(request), signals.RuleSubjectEntry)
}

// The caps of an answer of Configure that are tighter than those of a query hold on the raw bytes, before any decoder
// reads them.
func TestTheCapsOfAConfigureAnswerHoldBeforeItIsDecoded(t *testing.T) {
	admitted := func(r signals.ConfigureResponse) error {
		return admit("ConfigureResponse", marshal(t, r.ToProto()))
	}
	preview := func(n int) signals.ConfigureResponse {
		frames := make([]signals.Frame, n)
		for i := range frames {
			frames[i] = signals.NoData(signals.KindSeries, signals.StatusMissing, "")
		}
		return signals.ConfigureResponse{Preview: &signals.QueryResponse{Frames: frames}}
	}
	require.NoError(t, admitted(preview(signals.MaxPreviewFrames)))
	requireRule(t, admitted(preview(signals.MaxPreviewFrames+1)), signals.RuleWire)

	listed := func(sizes ...int) signals.ConfigureResponse {
		out := make([]signals.Datasource, len(sizes))
		for i, size := range sizes {
			out[i] = signals.Datasource{ID: "d" + strconv.Itoa(i)}
			for v, left := 0, size-len(out[i].ID); left > 0; v++ {
				name := "f" + strconv.Itoa(100+v)
				take := min(left-len(name), signals.MaxSettingValueBytes)
				out[i].Values = append(out[i].Values, signals.SettingValue{Name: name, Value: strings.Repeat("x", take)})
				left -= len(name) + take
			}
		}
		return signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: out}}
	}
	require.NoError(t, admitted(listed(signals.MaxDatasourceBytes, signals.MaxDatasourceBytes)))
	requireRule(t, admitted(listed(16, signals.MaxDatasourceBytes+1)), signals.RuleWire)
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
	wired := func(r signals.ConfigureResponse) error {
		data, err := proto.Marshal(r.ToProto())
		if err != nil {
			return err
		}
		return admit("ConfigureResponse", data)
	}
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
					f.CredentialSlots = append(f.CredentialSlots, signals.CredentialSlot{Name: strconv.Itoa(i)})
				}
			})
		},
		"MaxSlotOrigins": func(over int) error {
			return form(func(f *signals.Form) {
				f.CredentialSlots[0].Origins = nil
				for i := range signals.MaxSlotOrigins + over {
					f.CredentialSlots[0].Origins = append(f.CredentialSlots[0].Origins, "https://m"+strconv.Itoa(i))
				}
			})
		},
		"MaxOriginBytes": func(over int) error {
			return form(func(f *signals.Form) {
				f.CredentialSlots[0].Origins = []string{"https://" + a(signals.MaxOriginBytes-len("https://")+over)}
			})
		},
		"MaxDroppedValues": func(over int) error {
			return signals.ConfigureResponse{
				List: &signals.DatasourceList{}, DroppedValues: signals.MaxDroppedValues + over,
			}.Validate(configureWith(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} }))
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
		"MaxSourceTypes": func(over int) error {
			form := signals.Form{}
			for i := range signals.MaxSourceTypes + over {
				form.Types = append(form.Types, signals.SourceType{ID: "t" + strconv.Itoa(i), Name: "n"})
			}
			return form.Validate()
		},
		// A form gives no kind twice, and there are fewer kinds than the cap: the wire holds it.
		"MaxSourceTypeKinds": func(over int) error {
			form := signals.Form{Types: []signals.SourceType{
				{ID: "t", Name: "n", Kinds: make([]signals.Kind, signals.MaxSourceTypeKinds+over)},
			}}
			return wired(signals.ConfigureResponse{Settings: &form})
		},
		// A longer icon is left out by the SDK's own conversions: the wire holds what another sends.
		"MaxIconBytes": func(over int) error {
			response := signals.ConfigureResponse{Settings: &signals.Form{}}.ToProto()
			response.GetSettings().Types = []*signalspb.SourceType{{Id: "t", Icon: a(signals.MaxIconBytes + over)}}
			data, err := proto.Marshal(response)
			if err != nil {
				return err
			}
			return admit("ConfigureResponse", data)
		},
		"MaxTestChoices": func(over int) error {
			choices := &signals.TestChoices{Field: "f"}
			for i := range signals.MaxTestChoices + over {
				choices.Choices = append(choices.Choices, signals.TestChoice{Value: strconv.Itoa(i), Name: "n"})
			}
			saved := configureWith(func(r *signals.ConfigureRequest) { r.Test = &signals.Datasource{ID: "d1"} })
			return signals.ConfigureResponse{Test: &signals.TestResult{Choices: choices}}.Validate(saved)
		},
		// A test has each step once, and there are fewer steps than the cap: the wire holds it.
		"MaxTestChecks": func(over int) error {
			response := signals.ConfigureResponse{Test: &signals.TestResult{
				Checks: make([]signals.TestCheck, signals.MaxTestChecks+over),
			}}
			return wired(response)
		},
		"MaxSamplePoints": func(over int) error {
			return testedResult(func(r *signals.TestResult) {
				r.Sample.Points = samplePoints(signals.MaxSamplePoints + over)
			}).Validate(unsavedTest())
		},
		"MaxFoundSourcesSent": func(over int) error {
			found := signals.FoundSources{}
			for range signals.MaxFoundSourcesSent + over {
				found.Sources = append(found.Sources, signals.FoundSource{Type: "t", Name: "n"})
			}
			return found.Validate()
		},
		"MaxFoundIDBytes": func(over int) error {
			return signals.FoundSources{Sources: []signals.FoundSource{
				{Type: "t", Name: "n", ID: a(signals.MaxFoundIDBytes + over)},
			}}.Validate()
		},
		"MaxFoundKinds": func(over int) error {
			kinds := make([]string, signals.MaxFoundKinds+over)
			for i := range kinds {
				kinds[i] = "Kind" + strconv.Itoa(i)
			}
			return signals.FoundSources{ReadKinds: kinds}.Validate()
		},
		"MaxFoundWhereBytes": func(over int) error {
			return signals.FoundSources{Sources: []signals.FoundSource{
				{Type: "t", Name: "n", Where: a(signals.MaxFoundWhereBytes + over)},
			}}.Validate()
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
			if m.ParentFile() == file && name != "credential_slots" && name != "credential_slot" {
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
