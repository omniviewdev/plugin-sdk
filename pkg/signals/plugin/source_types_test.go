package signalsplugin_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func of(names ...string) []signals.SourceField {
	out := make([]signals.SourceField, len(names))
	for i, name := range names {
		out[i] = signals.SourceField{Name: name}
	}
	return out
}

// typedProvider has the form of urlForm with two types, of which "cloud" tries a sign-in.
func typedProvider(t *testing.T, configure operation) *configurable {
	p := settingsProvider(t, configure)
	p.form.Types = []signals.SourceType{
		{ID: "open", Name: "Open", Fields: of("url")},
		{ID: "cloud", Name: "Cloud", Fields: of("url"), TriesSignIn: true},
	}
	return p
}

func signedIn(kind, url string) signals.Datasource {
	d := newDatasource(url)
	d.Type, d.CredentialSlot = kind, "bearer"
	return d
}

func refusedSignIn() signals.ConfigureResponse {
	return signals.ConfigureResponse{Test: &signals.TestResult{
		Issues: []signals.SettingIssue{{Code: signals.IssueUnauthorized}},
		Checks: []signals.TestCheck{
			{Step: signals.CheckAnswered, Result: signals.CheckPassed, Milliseconds: 3},
			{Step: signals.CheckSignedIn, Result: signals.CheckFailed, Milliseconds: 4},
			{Step: signals.CheckHasData, Result: signals.CheckSkipped},
		},
	}}
}

func TestATestWithASignInReachesTheProviderWholeAndSaysWhatItFound(t *testing.T) {
	want := signedIn("cloud", "https://metrics.example/x")
	client := serveSettings(t, typedProvider(t,
		func(_ context.Context, r signals.ConfigureRequest) (signals.ConfigureResponse, error) {
			assert.Equal(t, &want, r.Test)
			return refusedSignIn(), nil
		}))
	got, err := client.Configure(t.Context(), testRequest(want))
	require.NoError(t, err)
	require.Equal(t, refusedSignIn().Test, got.Test)
}

func TestASignInIsSentOnlyWhereTheTypeAndThePinsAllowIt(t *testing.T) {
	// The provider fails the test when an operation reaches it.
	client := serveSettings(t, typedProvider(t, nil))
	for name, d := range map[string]signals.Datasource{
		"a type that tries no sign-in": signedIn("open", "https://metrics.example"),
		"a URL off the pins":           signedIn("cloud", "https://elsewhere.example"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := client.Configure(t.Context(), testRequest(d))
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}
}

// With no type, id and slot together, a test sends no sign-in, as before; its checks and its value are still said.
func TestATestWithNoSignInSaysNothingOfOneAndKeepsItsValue(t *testing.T) {
	sample := &signals.TestSample{Name: "Targets up", Unit: "count", Value: 4}
	for name, change := range map[string]func(*signals.Datasource){
		"a host that knows no types": func(d *signals.Datasource) { d.Type = "" },
		"no slot":                    func(d *signals.Datasource) { d.CredentialSlot = "" },
		"no id":                      func(d *signals.Datasource) { d.ID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			asked := signedIn("cloud", "https://metrics.example")
			change(&asked)
			answer := refusedSignIn()
			client := serveSettings(t, typedProvider(t,
				func(_ context.Context, r signals.ConfigureRequest) (signals.ConfigureResponse, error) {
					assert.Empty(t, r.Test.ID)
					assert.Empty(t, r.Test.CredentialSlot)
					assert.Equal(t, asked.Type, r.Test.Type)
					return answer, nil
				}))
			got, err := client.Configure(t.Context(), testRequest(asked))
			require.NoError(t, err)
			require.True(t, got.Test.OK, "a source that wanted a sign-in was reached")
			require.Equal(t, signals.CheckSkipped, got.Test.Checks[1].Result)
			require.Nil(t, got.Test.Sample)

			answer = signals.ConfigureResponse{Test: &signals.TestResult{OK: true, Sample: sample}}
			got, err = client.Configure(t.Context(), testRequest(asked))
			require.NoError(t, err)
			require.Equal(t, sample, got.Test.Sample)
		})
	}
}

// finder is a connection's plugin that says what it found.
type finder struct {
	*fake
	found signals.FoundSources
}

func (p finder) FindSources(_ context.Context, r signals.FindSourcesRequest) (signals.FoundSources, error) {
	if r.Connection != "prod" {
		p.t.Error("another connection was asked")
	}
	return p.found, nil
}

func findRequest(connection string) signals.FindSourcesRequest {
	return signals.FindSourcesRequest{Connection: connection, Deadline: 5 * time.Second}
}

func foundSources(n int) signals.FoundSources {
	out := signals.FoundSources{}
	for i := range n {
		out.Sources = append(out.Sources, signals.FoundSource{Type: "prometheus", Name: "p" + strconv.Itoa(i)})
	}
	return out
}

func TestFoundSourcesReachTheHost(t *testing.T) {
	client := serveSettings(t, finder{fake: neverCalled(t), found: foundSources(2)})
	got, err := client.FindSources(t.Context(), findRequest("prod"))
	require.NoError(t, err)
	require.Equal(t, foundSources(2), got)

	_, err = client.FindSources(t.Context(), findRequest("staging"))
	require.Equal(t, codes.NotFound, status.Code(err), "%v", err)

	// A host shows 64 and takes out what a person hid first, so it is given more than it shows: hiding lets the next in.
	more := serveSettings(t, finder{fake: neverCalled(t), found: foundSources(signals.MaxFoundSources + 6)})
	got, err = more.FindSources(t.Context(), findRequest("prod"))
	require.NoError(t, err)
	require.Len(t, got.Sources, signals.MaxFoundSources+6)
	require.False(t, got.More)

	many := serveSettings(t, finder{fake: neverCalled(t), found: foundSources(signals.MaxFoundSourcesSent + 6)})
	got, err = many.FindSources(t.Context(), findRequest("prod"))
	require.NoError(t, err)
	require.Len(t, got.Sources, signals.MaxFoundSourcesSent, "what is over the cap is left out")
	require.True(t, got.More)
}

// A plugin that has nothing to find, and one that was built before the call, are answered alike.
func TestAPluginThatFindsNothingIsUnimplemented(t *testing.T) {
	old := signalspb.SignalsPlugin_ServiceDesc
	old.Methods = slices.DeleteFunc(slices.Clone(old.Methods), func(m grpc.MethodDesc) bool {
		return m.MethodName == "FindSources"
	})
	for name, client := range map[string]*signalsplugin.Client{
		"a provider that is no finder": serveSettings(t, neverCalled(t)),
		"a plugin built before the call": signalsplugin.NewClient(serve(t, func(s *grpc.Server) {
			s.RegisterService(&old, signalsplugin.NewServer(neverCalled(t)))
		})),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := client.FindSources(t.Context(), findRequest("prod"))
			require.Equal(t, codes.Unimplemented, status.Code(err), "%v", err)
		})
	}
}

// A sign-in goes to one address that the host can name, so a test or a save with none is refused before the provider
// is called.
func TestASignInNeedsAnAddress(t *testing.T) {
	signInType := func(fields ...string) []signals.SourceType {
		return []signals.SourceType{{ID: "cloud", Name: "Cloud", Fields: of(fields...), TriesSignIn: true}}
	}
	noURL := signedIn("cloud", "")
	noValues := signedIn("cloud", "")
	noValues.Values = nil
	for name, tc := range map[string]struct {
		fields  []string
		request signals.ConfigureRequest
		want    codes.Code
	}{
		"a type with a text field only": {[]string{"note"}, testRequest(noValues), codes.Internal},
		"a type with two URL fields": {
			[]string{"url", "other"}, testRequest(signedIn("cloud", "https://metrics.example")), codes.Internal,
		},
		"an empty URL":    {[]string{"url"}, testRequest(noURL), codes.InvalidArgument},
		"no value at all": {[]string{"url"}, testRequest(noValues), codes.InvalidArgument},
		"a save with a pinned slot": {
			[]string{"url"}, configuration(func(r *signals.ConfigureRequest) { r.Save = &noURL }), codes.InvalidArgument,
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := settingsProvider(t, nil)
			p.form.Fields[0].Required = false
			p.form.Fields = append(p.form.Fields, signals.SettingField{Name: "other", Type: signals.SettingURL})
			p.form.Types = signInType(tc.fields...)
			_, err := serveSettings(t, p).Configure(t.Context(), tc.request)
			require.Equal(t, tc.want, status.Code(err), "%v", err)
		})
	}
}

func TestASignInThatWasNotSentWasNotAccepted(t *testing.T) {
	asked := newDatasource("https://metrics.example")
	client := serveSettings(t, typedProvider(t,
		func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
			return signals.ConfigureResponse{Test: &signals.TestResult{OK: true, Checks: []signals.TestCheck{
				{Step: signals.CheckAnswered, Result: signals.CheckPassed},
				{Step: signals.CheckSignedIn, Result: signals.CheckPassed},
			}}}, nil
		}))
	got, err := client.Configure(t.Context(), testRequest(asked))
	require.NoError(t, err)
	require.Equal(t, signals.CheckSkipped, got.Test.Checks[1].Result)
}

func TestABadFoundSourceIsLeftOutAndTheRestAreSaid(t *testing.T) {
	found := foundSources(signals.MaxFoundSources)
	bad := signals.FoundSource{Type: "prometheus", Name: "xoxb-aaaaaaaaaaaaaaaa"}
	found.Sources = append([]signals.FoundSource{bad, {Type: "prometheus", Name: "a\tb"}}, found.Sources...)
	got, err := serveSettings(t, finder{fake: neverCalled(t), found: found}).FindSources(t.Context(), findRequest("prod"))
	require.NoError(t, err)
	require.Equal(t, foundSources(signals.MaxFoundSources).Sources, got.Sources)
	require.True(t, got.More)

	// The client does the same for a plugin whose server does not.
	client := signalsplugin.NewClient(serveRogue(t, &rogue{
		find: func(context.Context, *signalspb.FindSourcesRequest) (*signalspb.FindSourcesResponse, error) {
			return signals.FoundSources{Sources: append([]signals.FoundSource{bad}, foundSources(1).Sources...)}.ToProto(), nil
		},
	}))
	got, err = client.FindSources(t.Context(), findRequest("prod"))
	require.NoError(t, err)
	require.Equal(t, signals.FoundSources{Sources: foundSources(1).Sources, More: true}, got)
}

func TestOfferedValuesReachTheHostCleanedAndCut(t *testing.T) {
	offered := &signals.TestChoices{Field: "note", Choices: []signals.TestChoice{
		{Value: "a", Name: "Prod\x1b[31m"},
		{Value: "a", Name: "again"},
		{Value: "b\n", Name: "not a value"},
		{Value: "xoxb-aaaaaaaaaaaaaaaa", Name: "a secret"},
		{Value: "c", Name: ""},
		{Value: "d", Name: strings.Repeat("\u00e9", signals.MaxDisplayBytes)},
	}}
	for i := range signals.MaxTestChoices {
		offered.Choices = append(offered.Choices, signals.TestChoice{Value: "v" + strconv.Itoa(i), Name: "n"})
	}
	p := typedProvider(t, func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
		return signals.ConfigureResponse{Test: &signals.TestResult{OK: true, Choices: offered}}, nil
	})
	p.form.Types[1].Fields = of("url", "note")
	client := serveSettings(t, p)
	got, err := client.Configure(t.Context(), testRequest(signedIn("cloud", "https://metrics.example")))
	require.NoError(t, err)
	require.True(t, got.Test.Choices.More)
	require.Len(t, got.Test.Choices.Choices, signals.MaxTestChoices)
	require.Equal(t, []signals.TestChoice{
		{Value: "a", Name: "Prod\ufffd[31m"},
		{Value: "c", Name: "c"},
		{Value: "d", Name: strings.Repeat("\u00e9", signals.MaxDisplayBytes/2)},
		{Value: "v0", Name: "n"},
	}, got.Test.Choices.Choices[:4])
}

// An anonymous source offers values as one that was signed in to does, so its test needs only the URL.
func TestATestWithNoSignInNeedsOnlyItsURLAndKeepsWhatIsOffered(t *testing.T) {
	offered := &signals.TestChoices{Field: "note", Choices: []signals.TestChoice{{Value: "a", Name: "A"}}}
	p := typedProvider(t, func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
		return signals.ConfigureResponse{Test: &signals.TestResult{OK: true, Choices: offered}}, nil
	})
	p.form.Fields[1].Required = true
	p.form.Types[0].Fields = []signals.SourceField{{Name: "url"}, {Name: "note", Required: true}}
	asked := newDatasource("https://metrics.example")
	asked.Type = "open"
	got, err := serveSettings(t, p).Configure(t.Context(), testRequest(asked))
	require.NoError(t, err)
	require.Equal(t, offered, got.Test.Choices)
}

func TestNoValueIsOfferedForAURLOrForAFieldOfAnotherType(t *testing.T) {
	for name, field := range map[string]string{
		"a URL": "url", "a field of another type": "note", "no field of the form": "gone",
	} {
		t.Run(name, func(t *testing.T) {
			p := typedProvider(t, func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
				return offering(field), nil
			})
			asked := signedIn("cloud", "https://metrics.example")
			got, err := serveSettings(t, p).Configure(t.Context(), testRequest(asked))
			require.NoError(t, err)
			require.True(t, got.Test.OK)
			require.Nil(t, got.Test.Choices)

			// The client does the same for a plugin whose server does not.
			form := p.form
			got, err = rogueSettings(t, signals.ConfigureResponse{Settings: &form}, offering(field)).
				Configure(t.Context(), testRequest(asked))
			require.NoError(t, err)
			require.Nil(t, got.Test.Choices)
		})
	}
}

func offering(field string) signals.ConfigureResponse {
	return signals.ConfigureResponse{Test: &signals.TestResult{OK: true, Choices: &signals.TestChoices{
		Field: field, Choices: []signals.TestChoice{{Value: "https://elsewhere.example", Name: "A"}},
	}}}
}

// rogueSettings is a plugin whose server checks nothing: it answers a read of its settings and then anything else.
func rogueSettings(t *testing.T, settings, answer signals.ConfigureResponse) *signalsplugin.Client {
	return signalsplugin.NewClient(serveRogue(t, &rogue{
		describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			return &signalspb.Catalog{Configure: true}, nil
		},
		configure: func(_ context.Context, m *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
			if m.GetSettings() != nil {
				return settings.ToProto(), nil
			}
			return answer.ToProto(), nil
		},
	}))
}

func TestARepeatedValueIsNotMoreAndABlankNameIsTheValue(t *testing.T) {
	p := typedProvider(t, func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
		return signals.ConfigureResponse{Test: &signals.TestResult{OK: true, Choices: &signals.TestChoices{
			Field: "note", Choices: []signals.TestChoice{{Value: "a", Name: "  "}, {Value: "a", Name: "again"}},
		}}}, nil
	})
	p.form.Types[1].Fields = of("url", "note")
	got, err := serveSettings(t, p).Configure(t.Context(), testRequest(signedIn("cloud", "https://metrics.example")))
	require.NoError(t, err)
	require.Equal(t, &signals.TestChoices{Field: "note", Choices: []signals.TestChoice{{Value: "a", Name: "a"}}},
		got.Test.Choices)
}

// What a later version may allow is left out of what is read, and never takes the answer with it.
func TestAnOptionalPartThatBreaksARuleIsLeftOut(t *testing.T) {
	form := urlForm()
	form.Fields = append(form.Fields, signals.SettingField{Name: "other", Type: signals.SettingURL})
	form.Types = []signals.SourceType{
		{ID: "two", Name: "Two URLs", Fields: of("url", "other", "gone"), TriesSignIn: true,
			Description: "one\ntwo"},
		{ID: "later-id", Name: "Another form of id"},
		{ID: "slot", Name: "A slot of later", CredentialSlots: []string{"gone"}},
	}
	got, err := rogueSettings(t, signals.ConfigureResponse{}, signals.ConfigureResponse{Settings: &form}).
		Configure(t.Context(), configuration(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} }))
	require.Error(t, err, "an answer of another operation is still refused: %v", got)

	read := func(answer signals.ConfigureResponse, request signals.ConfigureRequest) signals.ConfigureResponse {
		t.Helper()
		out, failure := rogueSettings(t, answer, answer).Configure(t.Context(), request)
		require.NoError(t, failure)
		return out
	}
	settings := read(signals.ConfigureResponse{Settings: &form}, configuration(func(r *signals.ConfigureRequest) {
		r.Settings = &signals.ReadSettings{}
	}))
	require.Equal(t, []signals.SourceType{{ID: "two", Name: "Two URLs", Fields: of("url", "other")}},
		settings.Settings.Types)

	saved := newDatasource("https://m")
	saved.Type = "later-id"
	list := read(signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: []signals.Datasource{saved}}},
		listRequest())
	require.Empty(t, list.List.Datasources[0].Type)

	tested := read(signals.ConfigureResponse{Test: &signals.TestResult{
		Issues: []signals.SettingIssue{{Code: signals.IssueUnreachable}},
		Checks: []signals.TestCheck{
			{Step: signals.CheckSignedIn, Result: signals.CheckFailed},
			{Step: signals.CheckAnswered, Result: signals.CheckPassed},
		},
		Sample:  &signals.TestSample{Name: "n", Unit: "count"},
		Choices: &signals.TestChoices{Field: "A later name"},
	}}, testRequest(signals.Datasource{ID: "d1"}))
	require.Equal(t, &signals.TestResult{Issues: []signals.SettingIssue{{Code: signals.IssueUnreachable}}}, tested.Test)
}

// A later version may raise a count that is sent. What a plugin of it says, up to four times the count of this one, is
// cut or left out as it is read, and never takes the answer with it; more than that refuses the answer.
func TestACountOfALaterPluginIsCutAsItIsRead(t *testing.T) {
	settingsRequest := configuration(func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} })
	byID := testRequest(signals.Datasource{ID: "d1"})
	types := func(n int) signals.ConfigureResponse {
		form := urlForm()
		for i := range n {
			form.Types = append(form.Types, signals.SourceType{ID: "t" + strconv.Itoa(i), Name: "n"})
		}
		return signals.ConfigureResponse{Settings: &form}
	}
	choices := func(n int) signals.ConfigureResponse {
		offered := &signals.TestChoices{Field: "note"}
		for i := range n {
			offered.Choices = append(offered.Choices, signals.TestChoice{Value: "v" + strconv.Itoa(i), Name: "n"})
		}
		return signals.ConfigureResponse{Test: &signals.TestResult{OK: true, Choices: offered}}
	}
	sample := func(n int) signals.ConfigureResponse {
		points := make([]signals.SamplePoint, n)
		for i := range points {
			points[i].Time = int64(i)
		}
		return signals.ConfigureResponse{Test: &signals.TestResult{
			OK: true, Sample: &signals.TestSample{Name: "n", Unit: "count", Points: points},
		}}
	}
	form := urlForm()
	read := func(
		t *testing.T, answer signals.ConfigureResponse, request signals.ConfigureRequest,
	) (signals.ConfigureResponse, error) {
		return rogueSettings(t, signals.ConfigureResponse{Settings: &form}, answer).Configure(t.Context(), request)
	}

	t.Run("types", func(t *testing.T) {
		most := types(4 * signals.MaxSourceTypes)
		got, err := rogueSettings(t, most, most).Configure(t.Context(), settingsRequest)
		require.NoError(t, err)
		require.Len(t, got.Settings.Types, signals.MaxSourceTypes)
		over := types(4*signals.MaxSourceTypes + 1)
		_, err = rogueSettings(t, over, over).Configure(t.Context(), settingsRequest)
		require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	})
	t.Run("offered values", func(t *testing.T) {
		got, err := read(t, choices(4*signals.MaxTestChoices), byID)
		require.NoError(t, err)
		require.Len(t, got.Test.Choices.Choices, signals.MaxTestChoices)
		require.True(t, got.Test.Choices.More)
		_, err = read(t, choices(4*signals.MaxTestChoices+1), byID)
		require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	})
	t.Run("points of a sample", func(t *testing.T) {
		got, err := read(t, sample(4*signals.MaxSamplePoints), byID)
		require.NoError(t, err)
		require.True(t, got.Test.OK)
		require.Nil(t, got.Test.Sample)
		_, err = read(t, sample(4*signals.MaxSamplePoints+1), byID)
		require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	})
	t.Run("found sources", func(t *testing.T) {
		found := func(n int) (signals.FoundSources, error) {
			return signalsplugin.NewClient(serveRogue(t, &rogue{
				find: func(context.Context, *signalspb.FindSourcesRequest) (*signalspb.FindSourcesResponse, error) {
					return foundSources(n).ToProto(), nil
				},
			})).FindSources(t.Context(), findRequest("prod"))
		}
		// The whole of what a reader takes is given on: a host cuts it to what it shows.
		got, err := found(signals.MaxFoundSourcesSent)
		require.NoError(t, err)
		require.Len(t, got.Sources, signals.MaxFoundSourcesSent)
		_, err = found(signals.MaxFoundSourcesSent + 1)
		require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	})
}

// A saved datasource is tested by its id alone: what it is offered is held to the type that it is listed with.
func TestASavedDatasourceIsOfferedValuesOfItsTypeOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		kind string
		want bool
	}{"a type with the field": {"cloud", true}, "a type without it": {"open", false}, "no type": {"", true}} {
		t.Run(name, func(t *testing.T) {
			saved := newDatasource("https://metrics.example")
			saved.Type = tc.kind
			list := signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: []signals.Datasource{saved}}}
			p := typedProvider(t, func(_ context.Context, r signals.ConfigureRequest) (signals.ConfigureResponse, error) {
				if r.List != nil {
					return list, nil
				}
				return offering("note"), nil
			})
			p.form.Types[1].Fields = of("url", "note")
			byID := testRequest(signals.Datasource{ID: "d1"})
			got, err := serveSettings(t, p).Configure(t.Context(), byID)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Test.Choices != nil)

			// The client does the same for a plugin whose server does not.
			form := p.form
			got, err = signalsplugin.NewClient(serveRogue(t, &rogue{
				describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
					return &signalspb.Catalog{Configure: true}, nil
				},
				configure: func(_ context.Context, m *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
					switch {
					case m.GetSettings() != nil:
						return signals.ConfigureResponse{Settings: &form}.ToProto(), nil
					case m.GetList() != nil:
						return list.ToProto(), nil
					}
					return offering("note").ToProto(), nil
				},
			})).Configure(t.Context(), byID)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Test.Choices != nil)
		})
	}
}

func TestASourceThatWantedASignInOffersNothing(t *testing.T) {
	answer := offering("note")
	answer.Test.OK = false
	answer.Test.Issues = []signals.SettingIssue{{Code: signals.IssueUnauthorized}}
	p := typedProvider(t, func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
		return answer, nil
	})
	got, err := serveSettings(t, p).Configure(t.Context(), testRequest(newDatasource("https://metrics.example")))
	require.NoError(t, err)
	require.Nil(t, got.Test.Choices)
}

// The client holds what a plugin whose server does not says to what it sent and to the form.
func TestTheClientHoldsATestToItsRequestAndToTheForm(t *testing.T) {
	form := urlForm()
	form.Fields = append(form.Fields, signals.SettingField{Name: "org", Type: signals.SettingInteger})
	answer := signals.ConfigureResponse{Test: &signals.TestResult{
		OK:     true,
		Checks: []signals.TestCheck{{Step: signals.CheckSignedIn, Result: signals.CheckPassed}},
		Choices: &signals.TestChoices{Field: "org", Choices: []signals.TestChoice{
			{Value: "abc", Name: "not a number"}, {Value: "7", Name: "Seven"},
		}},
	}}
	got, err := rogueSettings(t, signals.ConfigureResponse{Settings: &form}, answer).
		Configure(t.Context(), testRequest(newDatasource("https://metrics.example")))
	require.NoError(t, err)
	require.Equal(t, signals.CheckSkipped, got.Test.Checks[0].Result, "no sign-in was sent")
	require.Equal(t, &signals.TestChoices{
		Field: "org", Choices: []signals.TestChoice{{Value: "7", Name: "Seven"}}, More: true,
	}, got.Test.Choices)
}

// The reads that check the offered values have a part of what is left of the call: a list that does not answer costs
// the values and never the finished test.
func TestASlowListCostsTheOfferedValuesAndNotTheTest(t *testing.T) {
	const deadline = 8 * time.Second
	byID := testRequest(signals.Datasource{ID: "d1"})
	byID.Deadline = deadline
	stuck := func(ctx context.Context, r signals.ConfigureRequest) (signals.ConfigureResponse, error) {
		if r.List != nil {
			<-ctx.Done()
			return signals.ConfigureResponse{}, ctx.Err()
		}
		return offering("note"), nil
	}

	t.Run("the server", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := typedProvider(t, stuck)
			p.form.Types[1].Fields = of("url", "note")
			server := signalsplugin.NewServer(p, signalsplugin.WithConnections(connections{}),
				signalsplugin.WithCredentialSlots(func() []string { return []string{"bearer", "open"} }))
			started := time.Now()
			got, err := server.Configure(t.Context(), byID.ToProto())
			require.NoError(t, err)
			require.True(t, got.GetTest().GetOk())
			require.Nil(t, got.GetTest().GetChoices())
			require.Equal(t, deadline/4, time.Since(started))
		})
	})
	t.Run("the client", func(t *testing.T) {
		form := typedProvider(t, nil).form
		form.Types[1].Fields = of("url", "note")
		client := signalsplugin.NewClient(serveRogue(t, &rogue{
			describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
				return &signalspb.Catalog{Configure: true}, nil
			},
			configure: func(ctx context.Context, m *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
				switch {
				case m.GetSettings() != nil:
					return signals.ConfigureResponse{Settings: &form}.ToProto(), nil
				case m.GetList() != nil:
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return offering("note").ToProto(), nil
			},
		}))
		ctx, cancel := context.WithTimeout(t.Context(), deadline)
		defer cancel()
		short := byID
		short.Deadline = 2 * time.Second
		started := time.Now()
		got, err := client.Configure(ctx, short)
		require.NoError(t, err)
		require.True(t, got.Test.OK)
		require.Nil(t, got.Test.Choices)
		require.Less(t, time.Since(started), short.Deadline)
	})
}

func TestTheReasonOfAStepReachesTheHost(t *testing.T) {
	for _, reason := range signals.CheckReasons() {
		t.Run(string(reason), func(t *testing.T) {
			answer := signals.ConfigureResponse{Test: &signals.TestResult{
				Issues: []signals.SettingIssue{{Code: signals.IssueUnreachable}},
				Checks: []signals.TestCheck{{Step: signals.CheckAnswered, Result: signals.CheckFailed, Reason: reason}},
			}}
			client := serveSettings(t, typedProvider(t,
				func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) { return answer, nil }))
			got, err := client.Configure(t.Context(), testRequest(signedIn("cloud", "https://metrics.example")))
			require.NoError(t, err)
			require.Equal(t, answer.Test, got.Test)
		})
	}
}

// That a server wants a sign-in is what the plugin's own issue says, of a test that sent none: a step that failed for
// another cause says nothing of it, and one that the plugin skipped does.
func TestASignInThatWasWantedAndNotSentIsSaidToBeWanted(t *testing.T) {
	asked := signedIn("cloud", "https://metrics.example")
	asked.CredentialSlot = ""
	for name, c := range map[string]struct {
		issue  signals.SettingIssueCode
		step   signals.CheckResult
		given  signals.CheckReason
		reason signals.CheckReason
	}{
		"refused and failed":  {signals.IssueUnauthorized, signals.CheckFailed, "", signals.ReasonSignInWanted},
		"refused and skipped": {signals.IssueUnauthorized, signals.CheckSkipped, "", signals.ReasonSignInWanted},
		"a broken sign-in":    {signals.IssueFailed, signals.CheckFailed, "", ""},
		"a reason of its own": {
			signals.IssueUnauthorized, signals.CheckFailed, signals.ReasonLimitReached, signals.ReasonLimitReached,
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := serveSettings(t, typedProvider(t,
				func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
					return signals.ConfigureResponse{Test: &signals.TestResult{
						Issues: []signals.SettingIssue{{Code: c.issue}},
						Checks: []signals.TestCheck{{Step: signals.CheckSignedIn, Result: c.step, Reason: c.given}},
					}}, nil
				}))
			got, err := client.Configure(t.Context(), testRequest(asked))
			require.NoError(t, err)
			assert.Equal(t, signals.TestCheck{Step: signals.CheckSignedIn, Result: signals.CheckSkipped, Reason: c.reason},
				got.Test.Checks[0])
		})
	}
}

// A host says no reason of its own for a plugin whose server says none.
func TestTheClientInfersNoReason(t *testing.T) {
	asked := signedIn("cloud", "https://metrics.example")
	asked.CredentialSlot = ""
	answer := signals.ConfigureResponse{Test: &signals.TestResult{
		OK:     false,
		Issues: []signals.SettingIssue{{Code: signals.IssueUnreachable}},
		Checks: []signals.TestCheck{{Step: signals.CheckSignedIn, Result: signals.CheckFailed}},
	}}
	got, err := rogueSettings(t, answer, answer).Configure(t.Context(), testRequest(asked))
	require.NoError(t, err)
	assert.Equal(t, signals.TestCheck{Step: signals.CheckSignedIn, Result: signals.CheckSkipped}, got.Test.Checks[0])
}

// A plugin of a later version may say a reason that this host does not know: the step is kept as it is, with none.
func TestAReasonOfALaterPluginIsNoReason(t *testing.T) {
	answer := signals.ConfigureResponse{Test: &signals.TestResult{
		Issues: []signals.SettingIssue{{Code: signals.IssueFailed}},
		Checks: []signals.TestCheck{{Step: signals.CheckAnswered, Result: signals.CheckFailed}},
	}}
	message := answer.ToProto()
	message.GetTest().GetChecks()[0].Reason = signalspb.CheckReason(99)
	client := signalsplugin.NewClient(serveRogue(t, &rogue{
		describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			return &signalspb.Catalog{Configure: true}, nil
		},
		configure: func(context.Context, *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
			return message, nil
		},
	}))
	got, err := client.Configure(t.Context(), testRequest(signedIn("cloud", "https://metrics.example")))
	require.NoError(t, err)
	assert.Equal(t, answer.Test, got.Test)
}

func TestAnAnswerWithAReadKindThatIsNoneIsRefused(t *testing.T) {
	found := signals.FoundSources{Sources: foundSources(1).Sources, ReadKinds: []string{"a\tb"}}
	_, err := serveSettings(t, finder{fake: neverCalled(t), found: found}).FindSources(t.Context(), findRequest("prod"))
	require.Equal(t, codes.Internal, status.Code(err), "by the plugin's server: %v", err)

	// And by the host, of a plugin whose server does not.
	_, err = signalsplugin.NewClient(serveRogue(t, &rogue{
		find: func(context.Context, *signalspb.FindSourcesRequest) (*signalspb.FindSourcesResponse, error) {
			return found.ToProto(), nil
		},
	})).FindSources(t.Context(), findRequest("prod"))
	require.Equal(t, codes.Internal, status.Code(err), "by the client: %v", err)
}

// A fact that is too long for the SDK's plugin server to send costs a host that fact, and not the answer, however long
// it is.
func TestAHostDropsAFactThatIsTooLongAndKeepsTheSource(t *testing.T) {
	for _, length := range []int{signals.MaxFoundIDBytes + 1, 100 * signals.MaxFoundIDBytes} {
		found := foundSources(1)
		found.Sources[0].ID = strings.Repeat("a", length)
		found.Sources[0].ObjectKind = strings.Repeat("a", length)

		got, err := signalsplugin.NewClient(serveRogue(t, &rogue{
			find: func(context.Context, *signalspb.FindSourcesRequest) (*signalspb.FindSourcesResponse, error) {
				return found.ToProto(), nil
			},
		})).FindSources(t.Context(), findRequest("prod"))

		require.NoError(t, err, length)
		require.Equal(t, foundSources(1).Sources, got.Sources)
	}
}
