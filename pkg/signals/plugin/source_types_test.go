package signalsplugin_test

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// typedProvider has the form of urlForm with two types, of which "cloud" tries a sign-in.
func typedProvider(t *testing.T, configure operation) *configurable {
	p := settingsProvider(t, configure)
	p.form.Types = []signals.SourceType{
		{ID: "open", Name: "Open", Fields: []string{"url"}},
		{ID: "cloud", Name: "Cloud", Fields: []string{"url"}, TriesSignIn: true},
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
	return signals.FindSourcesRequest{Connection: connection, Deadline: configuration(func(*signals.ConfigureRequest) {}).Deadline}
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

	many := serveSettings(t, finder{fake: neverCalled(t), found: foundSources(signals.MaxFoundSources + 6)})
	got, err = many.FindSources(t.Context(), findRequest("prod"))
	require.NoError(t, err)
	require.Len(t, got.Sources, signals.MaxFoundSources, "what is over the cap is left out")

	bad := foundSources(1)
	bad.Sources[0].Address = "https://u:p@m"
	_, err = serveSettings(t, finder{fake: neverCalled(t), found: bad}).FindSources(t.Context(), findRequest("prod"))
	require.Equal(t, codes.Internal, status.Code(err), "%v", err)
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
