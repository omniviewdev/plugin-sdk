package signalsplugin_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// configurable is a fake provider with settings. It answers the read of its form itself, and every other operation
// goes to configure, or fails the test when that is not set.
type configurable struct {
	*fake
	form      signals.Form
	configure func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error)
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

func urlForm() signals.Form {
	return signals.Form{
		Fields:          []signals.SettingField{{Name: "url", Type: signals.SettingURL, Required: true}},
		CredentialSlots: []string{"bearer"},
	}
}

func settingsProvider(
	t *testing.T, configure func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error),
) *configurable {
	return &configurable{fake: neverCalled(t), form: urlForm(), configure: configure}
}

func saveRequest(url string) signals.ConfigureRequest {
	return signals.ConfigureRequest{
		Connection: "prod", Deadline: 5 * time.Second,
		Save: &signals.Datasource{Name: "n", Values: []signals.SettingValue{{Name: "url", Value: url}}},
	}
}

func listRequest() signals.ConfigureRequest {
	return signals.ConfigureRequest{Connection: "prod", Deadline: 5 * time.Second, List: &signals.ListDatasources{}}
}

func TestConfigureReachesTheProviderAndItsAnswerTheHost(t *testing.T) {
	saved := signals.Datasource{ID: "d1", Name: "n", Values: []signals.SettingValue{{Name: "url", Value: "https://m"}}}
	client := serveProvider(t, settingsProvider(t,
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
	got, err = client.Configure(t.Context(), signals.ConfigureRequest{
		Connection: "prod", Deadline: time.Second, Settings: &signals.ReadSettings{},
	})
	require.NoError(t, err)
	require.Equal(t, urlForm(), *got.Settings)
}

func TestAProviderWithoutConfigureIsUnimplemented(t *testing.T) {
	client := serveProvider(t, neverCalled(t))
	_, err := client.Configure(t.Context(), listRequest())
	require.Equal(t, codes.Unimplemented, status.Code(err), "the host reads that as unsupported")
}

func TestARefusedConfigureRequestRunsNoProviderCode(t *testing.T) {
	provider := settingsProvider(t, nil)
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) })
	save := saveRequest("https://m")
	for name, data := range map[string][]byte{
		"no operation": marshal(t, signals.ConfigureRequest{Connection: "prod", Deadline: time.Second}.ToProto()),
		"no connection": marshal(t, signals.ConfigureRequest{
			Deadline: time.Second, List: &signals.ListDatasources{},
		}.ToProto()),
		"an unknown field": protowire.AppendVarint(
			protowire.AppendTag(marshal(t, save.ToProto()), 99, protowire.VarintType), 1),
		"more values than the cap": marshal(t, signals.ConfigureRequest{
			Connection: "prod", Deadline: time.Second,
			Save: &signals.Datasource{Name: "n", Values: make([]signals.SettingValue, signals.MaxSettingFields+1)},
		}.ToProto()),
	} {
		t.Run(name, func(t *testing.T) {
			err := invokeRaw(t, conn, signalspb.SignalsPlugin_Configure_FullMethodName, data)
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}
}

func TestAValueThatTheFormRefusesNeverReachesTheOperation(t *testing.T) {
	client := serveProvider(t, settingsProvider(t, nil))
	test := saveRequest("https://m")
	test.Test, test.Save = test.Save, nil
	test.Test.Values[0].Value = "https://admin:hunter2@m"
	for _, request := range []signals.ConfigureRequest{saveRequest("https://admin:hunter2@m"), test} {
		_, err := client.Configure(t.Context(), request)
		require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		require.NotContains(t, err.Error(), "hunter2")
	}
}

func TestAConfigureAnswerThatBreaksTheContractIsInternal(t *testing.T) {
	smuggled := signals.Datasource{ID: "d1", Name: "n", Values: []signals.SettingValue{{Name: "bearer", Value: "hunter2"}}}
	for name, reply := range map[string]signals.ConfigureResponse{
		"the result of another operation": {Deleted: &signals.Deleted{}},
		"no result":                       {},
		"a value that the form does not declare": {
			List: &signals.DatasourceList{Datasources: []signals.Datasource{smuggled}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := serveProvider(t, settingsProvider(t,
				func(context.Context, signals.ConfigureRequest) (signals.ConfigureResponse, error) { return reply, nil }))
			got, err := client.Configure(t.Context(), listRequest())
			require.Equal(t, codes.Internal, status.Code(err), "%v", err)
			require.Equal(t, signals.ConfigureResponse{}, got)
			require.NotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestAFormThatBreaksTheContractIsInternalAndStopsTheOperation(t *testing.T) {
	provider := settingsProvider(t, nil)
	provider.form.Fields = append(provider.form.Fields, signals.SettingField{Name: "token", Type: signals.SettingText})
	_, err := serveProvider(t, provider).Configure(t.Context(), saveRequest("https://m"))
	require.Equal(t, codes.Internal, status.Code(err), "%v", err)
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
				configure: func(context.Context, *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
					return reply.ToProto(), nil
				},
			}))
			got, err := client.Configure(t.Context(), signals.ConfigureRequest{
				Connection: "prod", Deadline: time.Second, Settings: &signals.ReadSettings{},
			})
			require.Equal(t, codes.Internal, status.Code(err), "%v", err)
			require.Equal(t, signals.ConfigureResponse{}, got)
		})
	}
}

func TestAConfigureErrorOfTheProviderIsItsCodeAndNoText(t *testing.T) {
	client := serveProvider(t, settingsProvider(t,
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
			}))
		_, err := server.Configure(t.Context(), listRequest().ToProto())
		require.NoError(t, err)
	})
}
