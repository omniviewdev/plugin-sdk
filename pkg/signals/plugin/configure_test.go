package signalsplugin_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// connections is the registry of a plugin that has started the one connection "prod".
type connections struct{}

func (connections) WithConnection(
	ctx context.Context, route resourcev2.AccessRoute, fn func(context.Context, types.Connection) error,
) error {
	if route.Connection != "prod" {
		return resourcev2.NewError("NOT_FOUND", "Connection was not loaded.")
	}
	return fn(ctx, types.Connection{ID: route.Connection})
}

// configurable is a fake provider with settings. It answers the read of its form and Describe itself, and every other
// operation goes to configure, or fails the test when that is not set.
type configurable struct {
	*fake
	form      signals.Form
	configure func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error)
	// broken is what Describe fails with.
	broken error
}

func (p *configurable) Describe(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
	return signals.Catalog{}, p.broken
}

func (p *configurable) Configure(
	ctx context.Context, r signals.ConfigureRequest,
) (signals.ConfigureResponse, error) {
	if r.Settings != nil {
		form := p.form
		return signals.ConfigureResponse{Settings: &form}, nil
	}
	if p.configure == nil {
		p.t.Errorf("provider code ran: an operation of Configure")
		return signals.ConfigureResponse{}, nil
	}
	return p.configure(ctx, r)
}

type operation = func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error)

func urlForm() signals.Form {
	return signals.Form{
		Fields: []signals.SettingField{
			{Name: "url", Type: signals.SettingURL, Required: true},
			{Name: "note", Type: signals.SettingText},
		},
		CredentialSlots: []signals.CredentialSlot{
			{Name: "bearer", Origins: []string{"https://metrics.example"}}, {Name: "open"},
		},
	}
}

func settingsProvider(t *testing.T, configure operation) *configurable {
	return &configurable{fake: neverCalled(t), form: urlForm(), configure: configure}
}

// serveSettings serves a provider as a plugin that has a started connection "prod" and declared both slots.
func serveSettings(t testing.TB, provider signals.Provider) *signalsplugin.Client {
	t.Helper()
	return signalsplugin.NewClient(serve(t, func(s *grpc.Server) {
		signalsplugin.RegisterServer(s, provider, signalsplugin.WithConnections(connections{}),
			signalsplugin.WithCredentialSlots(func() []string { return []string{"bearer", "open"} }))
	}))
}

func configuration(change func(*signals.ConfigureRequest)) signals.ConfigureRequest {
	r := signals.ConfigureRequest{Connection: "prod", Deadline: 5 * time.Second}
	change(&r)
	return r
}

func newDatasource(url string) signals.Datasource {
	return signals.Datasource{ID: "d1", Name: "n", Values: []signals.SettingValue{{Name: "url", Value: url}}}
}

func saveRequest(url string) signals.ConfigureRequest {
	d := newDatasource(url)
	return configuration(func(r *signals.ConfigureRequest) { r.Save = &d })
}

func testRequest(d signals.Datasource) signals.ConfigureRequest {
	return configuration(func(r *signals.ConfigureRequest) { r.Test = &d })
}

func listRequest() signals.ConfigureRequest {
	return configuration(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} })
}

func echoSave(_ context.Context, r signals.ConfigureRequest) (signals.ConfigureResponse, error) {
	return signals.ConfigureResponse{Saved: r.Save}, nil
}

func TestConfigureReachesTheProviderAndItsAnswerTheHost(t *testing.T) {
	saved := newDatasource("https://m")
	client := serveSettings(t, settingsProvider(t,
		func(_ context.Context, r signals.ConfigureRequest) (signals.ConfigureResponse, error) {
			if r.List != nil {
				return signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: []signals.Datasource{saved}}}, nil
			}
			require.Equal(t, saveRequest("https://m"), r)
			return signals.ConfigureResponse{Saved: &saved}, nil
		}))

	got, err := client.Configure(t.Context(), saveRequest("https://m"))
	require.NoError(t, err)
	require.Equal(t, &saved, got.Saved)
	got, err = client.Configure(t.Context(), listRequest())
	require.NoError(t, err)
	require.Equal(t, []signals.Datasource{saved}, got.List.Datasources)
	require.Zero(t, got.DroppedValues)
	got, err = client.Configure(t.Context(), configuration(func(r *signals.ConfigureRequest) {
		r.Settings = &signals.ReadSettings{}
	}))
	require.NoError(t, err)
	require.Equal(t, urlForm(), *got.Settings)
}

// A plugin's server says in the catalog whether it serves Configure, whatever the provider puts there, and a client
// sends none to a plugin that has not said it: one that was built before the call cannot say it.
func TestAPeerThatDidNotSayThatItServesConfigureIsSentNone(t *testing.T) {
	client := signalsplugin.NewClient(serveRogue(t, &rogue{
		describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			return &signalspb.Catalog{}, nil
		},
		configure: func(context.Context, *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
			t.Error("Configure was sent to a plugin that did not say that it serves it")
			return &signalspb.ConfigureResponse{}, nil
		},
	}))
	_, err := client.Configure(t.Context(), listRequest())
	require.Equal(t, codes.Unimplemented, status.Code(err), "%v", err)
	require.Equal(t, signals.FailUnsupported.Sentence(), status.Convert(err).Message())
}

func TestTheCatalogSaysWhetherThePluginServesConfigure(t *testing.T) {
	served := serveSettings(t, settingsProvider(t, nil))
	catalog, err := served.Describe(t.Context(), validDescribe())
	require.NoError(t, err)
	require.True(t, catalog.Configure)

	plain := &fake{t: t, describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
		return signals.Catalog{Configure: true}, nil
	}}
	catalog, err = serveSettings(t, plain).Describe(t.Context(), validDescribe())
	require.NoError(t, err)
	require.False(t, catalog.Configure, "a provider with no settings, whatever it says")
}

func TestAProviderWithoutConfigureIsUnimplemented(t *testing.T) {
	plain := &fake{t: t, describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
		return signals.Catalog{}, nil
	}}
	_, err := serveSettings(t, plain).Configure(t.Context(), listRequest())
	require.Equal(t, codes.Unimplemented, status.Code(err), "the host reads that as unsupported")
}

// A provider whose catalog depends on a source that is broken must still take the save that mends it: a client that
// could not read the catalog sends Configure, and a plugin that does not know it answers Unimplemented.
func TestAPluginWhoseDescribeFailsIsStillSentItsSave(t *testing.T) {
	provider := settingsProvider(t, echoSave)
	provider.broken = signals.Unavailable(nil)
	got, err := serveSettings(t, provider).Configure(t.Context(), saveRequest("https://m"))
	require.NoError(t, err)
	require.Equal(t, "d1", got.Saved.ID)

	for name, tc := range map[string]struct {
		describe codes.Code
		sent     bool
	}{
		"a plugin that does not know Configure": {codes.Unavailable, true},
		"a plugin that does not know Describe":  {codes.Unimplemented, false},
	} {
		t.Run(name, func(t *testing.T) {
			sent := false
			client := signalsplugin.NewClient(serveRogue(t, &rogue{
				describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
					return nil, status.Error(tc.describe, "no")
				},
				configure: func(context.Context, *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
					sent = true
					return nil, status.Error(codes.Unimplemented, "unknown method")
				},
			}))
			_, refused := client.Configure(t.Context(), listRequest())
			require.Equal(t, codes.Unimplemented, status.Code(refused), "%v", refused)
			require.Equal(t, signals.FailUnsupported.Sentence(), status.Convert(refused).Message())
			require.Equal(t, tc.sent, sent)
		})
	}
}

// What a slot is pinned to is checked against the URLs of a datasource, so a form that pins one and has no URL says
// its destination in a field that nothing checks.
func TestAFormThatPinsASlotAndHasNoURLIsInternal(t *testing.T) {
	provider := settingsProvider(t, nil)
	provider.form.Fields = []signals.SettingField{{Name: "host", Type: signals.SettingText}}
	for _, request := range []signals.ConfigureRequest{
		listRequest(), configuration(func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} }),
	} {
		_, err := serveSettings(t, provider).Configure(t.Context(), request)
		require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	}
}

// What a plugin holds that looks like a credential never reaches the host, and does not take the rest with it.
func TestACredentialInAnAnswerIsDroppedByBothEnds(t *testing.T) {
	leaking := newDatasource("https://m")
	leaking.Values = append(leaking.Values, signals.SettingValue{Name: "note", Value: "Bearer hunter2hunter2"})
	reply := signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: []signals.Datasource{leaking}}}
	served := serveSettings(t, settingsProvider(t,
		func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) { return reply, nil }))
	rogued := signalsplugin.NewClient(serveRogue(t, &rogue{
		describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			return &signalspb.Catalog{Configure: true}, nil
		},
		configure: func(context.Context, *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
			return reply.ToProto(), nil
		},
	}))
	for name, client := range map[string]*signalsplugin.Client{"the SDK's server": served, "another's": rogued} {
		t.Run(name, func(t *testing.T) {
			got, err := client.Configure(t.Context(), listRequest())
			require.NoError(t, err)
			require.Equal(t, []signals.Datasource{newDatasource("https://m")}, got.List.Datasources)
			require.Equal(t, 1, got.DroppedValues)
		})
	}
}

// The operation runs under the admission of its connection, as the resources' own calls do. A plugin that has no
// registry of connections does not serve Configure.
func TestAConfigureOfAConnectionThatIsNotAdmittedRunsNoProviderCode(t *testing.T) {
	client := serveSettings(t, settingsProvider(t, nil))
	request := listRequest()
	request.Connection = "staging"
	_, err := client.Configure(t.Context(), request)
	require.Equal(t, codes.NotFound, status.Code(err), "%v", err)

	without := serveProvider(t, settingsProvider(t, nil))
	_, err = without.Configure(t.Context(), listRequest())
	require.Equal(t, codes.Unimplemented, status.Code(err), "%v", err)
}

func TestARefusedConfigureRequestRunsNoProviderCode(t *testing.T) {
	provider := settingsProvider(t, nil)
	conn := serve(t, func(s *grpc.Server) {
		signalsplugin.RegisterServer(s, provider, signalsplugin.WithConnections(connections{}))
	})
	save := saveRequest("https://m")
	for name, data := range map[string][]byte{
		"no operation": marshal(t, signals.ConfigureRequest{Connection: "prod", Deadline: time.Second}.ToProto()),
		"no connection": marshal(t, signals.ConfigureRequest{
			Deadline: time.Second, List: &signals.ListDatasources{},
		}.ToProto()),
		"an unknown field": protowire.AppendVarint(
			protowire.AppendTag(marshal(t, save.ToProto()), 99, protowire.VarintType), 1),
		"a secret for a value": marshal(t, saveRequest("https://u:hunter2@metrics.example").ToProto()),
		"more values than the cap": marshal(t, signals.ConfigureRequest{
			Connection: "prod", Deadline: time.Second,
			Save: &signals.Datasource{ID: "d1", Name: "n", Values: make([]signals.SettingValue, signals.MaxSettingFields+1)},
		}.ToProto()),
	} {
		t.Run(name, func(t *testing.T) {
			err := invokeRaw(t, conn, signalspb.SignalsPlugin_Configure_FullMethodName, data)
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
			require.NotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestAValueThatTheFormRefusesNeverReachesTheOperation(t *testing.T) {
	client := serveSettings(t, settingsProvider(t, nil))
	unknown := newDatasource("https://metrics.example")
	unknown.Values = append(unknown.Values, signals.SettingValue{Name: "other", Value: "x"})
	wrongSlot := newDatasource("https://metrics.example")
	wrongSlot.CredentialSlot = "nosuch"
	for name, request := range map[string]signals.ConfigureRequest{
		"a URL of another type":        saveRequest("ftp://m"),
		"a value of no field":          testRequest(unknown),
		"a slot that the form has not": testRequest(wrongSlot),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := client.Configure(t.Context(), request)
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}
}

// A credential is bound to a slot, and a destination is what a person types. A slot that the provider pins to origins
// takes no datasource of another one.
func TestASaveOutsideTheOriginsOfItsSlotNeverReachesTheOperation(t *testing.T) {
	client := serveSettings(t, settingsProvider(t, nil))
	for _, url := range []string{
		"https://attacker.example", "http://metrics.example", "https://metrics.example:8443",
		"https://metrics.example.attacker.example/path",
	} {
		request := saveRequest(url)
		request.Save.CredentialSlot = "bearer"
		_, err := client.Configure(t.Context(), request)
		require.Equal(t, codes.InvalidArgument, status.Code(err), "%s: %v", url, err)
	}

	client = serveSettings(t, settingsProvider(t, echoSave))
	for slot, url := range map[string]string{
		"bearer": "https://METRICS.example:443/prom", "open": "https://anywhere.example", "": "https://anywhere.example",
	} {
		request := saveRequest(url)
		request.Save.CredentialSlot = slot
		_, err := client.Configure(t.Context(), request)
		require.NoError(t, err, "slot %q: %s", slot, url)
	}
}

func TestAFormThatNamesASlotThatThePluginDidNotDeclareIsInternal(t *testing.T) {
	provider := settingsProvider(t, nil)
	provider.form.CredentialSlots = append(provider.form.CredentialSlots, signals.CredentialSlot{Name: "undeclared"})
	for _, request := range []signals.ConfigureRequest{
		saveRequest("https://m"),
		configuration(func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} }),
	} {
		_, err := serveSettings(t, provider).Configure(t.Context(), request)
		require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	}
	provider.form = urlForm()
	provider.form.CredentialSlots[0].Origins = []string{"https://metrics.example/path"}
	_, err := serveSettings(t, provider).Configure(t.Context(), saveRequest("https://m"))
	require.Equal(t, codes.Internal, status.Code(err), "a pin that is no origin: %v", err)
}

// A test of values that are not saved runs with no credential: the provider is given no id and no slot to find one
// by, and its answer says only that the source was reached, was not, or that a value is wrong.
func TestATestOfValuesThatAreNotSavedCarriesNoCredential(t *testing.T) {
	var got signals.Datasource
	answer := signals.TestResult{}
	client := serveSettings(t, settingsProvider(t,
		func(_ context.Context, r signals.ConfigureRequest) (signals.ConfigureResponse, error) {
			got = *r.Test
			return signals.ConfigureResponse{Test: &answer}, nil
		}))
	values := newDatasource("https://attacker.example")
	values.CredentialSlot = "bearer"
	issue := func(field string, code signals.SettingIssueCode) signals.SettingIssue {
		return signals.SettingIssue{Field: field, Code: code}
	}
	for name, tc := range map[string]struct {
		answer, want signals.TestResult
	}{
		"passed": {signals.TestResult{OK: true}, signals.TestResult{OK: true}},
		"a source that wants a credential was reached": {
			signals.TestResult{Issues: []signals.SettingIssue{issue("", signals.IssueUnauthorized)}},
			signals.TestResult{OK: true},
		},
		"a failure": {
			signals.TestResult{Issues: []signals.SettingIssue{issue("", signals.IssueFailed)}},
			signals.TestResult{Issues: []signals.SettingIssue{issue("", signals.IssueUnreachable)}},
		},
		"a missing value": {
			signals.TestResult{Issues: []signals.SettingIssue{issue("url", signals.IssueRequired)}},
			signals.TestResult{Issues: []signals.SettingIssue{issue("url", signals.IssueInvalid)}},
		},
		"not passed, and nothing said": {
			signals.TestResult{},
			signals.TestResult{Issues: []signals.SettingIssue{issue("", signals.IssueUnreachable)}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			answer = tc.answer
			response, err := client.Configure(t.Context(), testRequest(values))
			require.NoError(t, err)
			require.Equal(t, &tc.want, response.Test)
			require.Equal(t, signals.Datasource{Name: "n", Values: values.Values}, got, "no id and no slot")
		})
	}

	answer = signals.TestResult{Issues: []signals.SettingIssue{issue("", signals.IssueUnauthorized)}}
	response, err := client.Configure(t.Context(), testRequest(signals.Datasource{ID: "d1"}))
	require.NoError(t, err)
	require.Equal(t, &answer, response.Test, "a saved datasource is tested with its credential")
	require.Equal(t, signals.Datasource{ID: "d1"}, got)
}

func TestAValueOfASettingThatTheFormNoLongerHasIsDroppedAndCounted(t *testing.T) {
	old := newDatasource("https://m")
	old.Values = append(old.Values, signals.SettingValue{Name: "token", Value: "hunter2"},
		signals.SettingValue{Name: "removed", Value: "x"})
	client := serveSettings(t, settingsProvider(t,
		func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
			return signals.ConfigureResponse{List: &signals.DatasourceList{Datasources: []signals.Datasource{old}}}, nil
		}))
	got, err := client.Configure(t.Context(), listRequest())
	require.NoError(t, err)
	require.Equal(t, []signals.Datasource{newDatasource("https://m")}, got.List.Datasources)
	require.Equal(t, 2, got.DroppedValues)
	require.Len(t, old.Values, 3, "what the provider holds is not changed")
}

func TestAConfigureAnswerThatBreaksTheContractIsInternal(t *testing.T) {
	for name, reply := range map[string]signals.ConfigureResponse{
		"the result of another operation": {Deleted: &signals.Deleted{}},
		"no result":                       {},
		"a datasource with no id": {
			List: &signals.DatasourceList{Datasources: []signals.Datasource{{Name: "n"}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := serveSettings(t, settingsProvider(t,
				func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) { return reply, nil }))
			got, err := client.Configure(t.Context(), listRequest())
			require.Equal(t, codes.Internal, status.Code(err), "%v", err)
			require.Equal(t, signals.ConfigureResponse{}, got)
		})
	}
}

func TestAFormThatBreaksTheContractIsInternalAndStopsTheOperation(t *testing.T) {
	provider := settingsProvider(t, nil)
	provider.form.Fields = append(provider.form.Fields, signals.SettingField{Name: "token", Type: signals.SettingText})
	_, err := serveSettings(t, provider).Configure(t.Context(), saveRequest("https://m"))
	require.Equal(t, codes.Internal, status.Code(err), "%v", err)
}

// What a host would send with a secret in it is refused by the client before it is sent.
func TestASecretIsNeverSent(t *testing.T) {
	client := signalsplugin.NewClient(serveRogue(t, &rogue{}))
	request := saveRequest("https://m")
	request.Save.Values = append(request.Save.Values,
		signals.SettingValue{Name: "note", Value: "ghp_0123456789abcdefghij"})
	_, err := client.Configure(t.Context(), request)
	require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
	require.NotContains(t, err.Error(), "ghp_")
}

// What a plugin that is not this SDK's sends is admitted, decoded and checked by the client as it is by the server.
func TestTheClientRefusesAConfigureAnswerThatBreaksTheContract(t *testing.T) {
	long := signals.ConfigureResponse{Discover: &signals.DiscoverResult{
		Values: make([]string, signals.MaxDiscoveryValues+1),
	}}
	smuggled := signals.ConfigureResponse{Settings: &signals.Form{
		Fields: []signals.SettingField{{Name: "password", Type: signals.SettingText}},
	}}
	for name, reply := range map[string]signals.ConfigureResponse{
		"more values than the cap": long,
		"a form with a secret":     smuggled,
		"another operation":        {Deleted: &signals.Deleted{}},
	} {
		t.Run(name, func(t *testing.T) {
			client := signalsplugin.NewClient(serveRogue(t, &rogue{
				describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
					return &signalspb.Catalog{Configure: true}, nil
				},
				configure: func(context.Context, *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
					return reply.ToProto(), nil
				},
			}))
			got, err := client.Configure(t.Context(),
				configuration(func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} }))
			require.Equal(t, codes.Internal, status.Code(err), "%v", err)
			require.Equal(t, signals.ConfigureResponse{}, got)
		})
	}
}

func TestAConfigureErrorOfTheProviderIsItsCodeAndNoText(t *testing.T) {
	client := serveSettings(t, settingsProvider(t,
		func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) {
			return signals.ConfigureResponse{}, signals.Unavailable(errors.New("token=hunter2"))
		}))
	_, err := client.Configure(t.Context(), saveRequest("https://m"))
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.Equal(t, signals.FailUnavailable.Sentence(), status.Convert(err).Message())
}

func TestTheDeadlineOfAConfigureRequestIsTheProvidersDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := signalsplugin.NewServer(settingsProvider(t,
			func(ctx context.Context, _ signals.ConfigureRequest) (signals.ConfigureResponse, error) {
				deadline, ok := ctx.Deadline()
				require.True(t, ok)
				require.Equal(t, 5*time.Second, time.Until(deadline))
				return signals.ConfigureResponse{List: &signals.DatasourceList{}}, nil
			}), signalsplugin.WithConnections(connections{}),
			signalsplugin.WithCredentialSlots(func() []string { return []string{"bearer", "open"} }))
		_, err := server.Configure(t.Context(), listRequest().ToProto())
		require.NoError(t, err)
	})
}

// A plugin built with RegisterPlugin takes its connections from the SDK's registry and its slots from what it declared
// to the credential service, whichever was registered first.
func TestARegisteredPluginChecksItsFormAgainstWhatItDeclared(t *testing.T) {
	p := newRegistrationPlugin(t)
	provider := settingsProvider(t, echoSave)
	provider.form = signals.Form{
		Fields:          urlForm().Fields,
		CredentialSlots: []signals.CredentialSlot{{Name: "bearer"}},
	}
	require.NoError(t, signalsplugin.RegisterPlugin(p, provider))
	require.NoError(t, credential.RegisterPlugin(p, credential.PluginOpts{
		Slots: []credential.Slot{{Name: "bearer", Accepts: []string{credential.TypeBearer}}},
	}))
	registered, ok := p.GetPluginMap()[signalsplugin.PluginID].(*signalsplugin.Plugin)
	require.True(t, ok)
	registered.BindConnectionContextProvider(connections{})
	conn := serve(t, func(s *grpc.Server) { require.NoError(t, registered.GRPCServer(nil, s)) })
	client, err := plugin.GRPCPlugin(registered).GRPCClient(t.Context(), nil, conn)
	require.NoError(t, err)
	remote, ok := client.(signals.Configurer)
	require.True(t, ok)

	_, err = remote.Configure(t.Context(), saveRequest("https://m"))
	require.NoError(t, err)
	provider.form.CredentialSlots = []signals.CredentialSlot{{Name: "undeclared"}}
	_, err = remote.Configure(t.Context(), saveRequest("https://m"))
	require.Equal(t, codes.Internal, status.Code(err), "%v", err)
}
