package settings

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"
)

type settingValueWireServer struct {
	settingspb.UnimplementedSettingsPluginServer

	values map[string]*anypb.Any
}

func (s *settingValueWireServer) GetSettingValue(
	_ context.Context,
	request *settingspb.GetSettingValueRequest,
) (*settingspb.GetSettingValueResponse, error) {
	value, ok := s.values[request.GetId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "setting does not exist")
	}
	return &settingspb.GetSettingValueResponse{Value: value}, nil
}

func TestClientGetSettingValueRPCDecodesValuesAndErrors(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  any
	}{
		{name: "integer", value: 23, want: float64(23)},
		{name: "string", value: "ready", want: "ready"},
		{name: "empty string", value: "", want: ""},
		{name: "boolean", value: false, want: false},
		{
			name:  "structured",
			value: map[string]any{"limit": 7, "names": []string{"a", "b"}},
			want:  map[string]any{"limit": float64(7), "names": []any{"a", "b"}},
		},
		{name: "null", value: nil, want: nil},
	}
	values := make(map[string]*anypb.Any, len(cases)+3)
	for _, tc := range cases {
		encoded, err := ConvertInterfaceToAny(tc.value)
		require.NoError(t, err)
		values[tc.name] = encoded
	}
	invalidJSON, err := anypb.New(wrapperspb.Bytes([]byte("{")))
	require.NoError(t, err)
	wrongEnvelope, err := anypb.New(wrapperspb.String("not a settings envelope"))
	require.NoError(t, err)
	values["invalid JSON"] = invalidJSON
	values["wrong envelope"] = wrongEnvelope
	values["missing envelope"] = nil

	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	settingspb.RegisterSettingsPluginServer(server, &settingValueWireServer{values: values})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		if serveErr := <-done; serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
			t.Errorf("owned settings RPC server: %v", serveErr)
		}
	})
	connection, err := grpc.NewClient(
		"passthrough:///settings-contract",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	waitForSettingsConnection(t, connection)
	client := &Client{client: settingspb.NewSettingsPluginClient(connection)}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			value, err := client.GetSettingValue(tc.name)
			require.NoError(t, err)
			require.Equal(t, tc.want, value)
		})
	}
	for _, name := range []string{"invalid JSON", "wrong envelope", "missing envelope"} {
		t.Run(name, func(t *testing.T) {
			_, err := client.GetSettingValue(name)
			require.Error(t, err)
		})
	}
	t.Run("transport error", func(t *testing.T) {
		_, err := client.GetSettingValue("unknown setting")
		require.Equal(t, codes.NotFound, status.Code(err))
	})
}

// waitForSettingsConnection preserves a bounded readiness wait for in-memory RPC fixtures.
func waitForSettingsConnection(t *testing.T, connection *grpc.ClientConn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	connection.Connect()
	for {
		state := connection.GetState()
		if state == connectivity.Ready {
			return
		}
		require.True(t, connection.WaitForStateChange(ctx, state), "settings RPC connection did not become ready")
	}
}

// scriptedPlugin answers a commit with one canned reply and records the frames the client sends. gRPC does not
// promise that the plugin reads a frame sent just before the client cancels, so what the client emits is checked
// here, on its side of the stream.
type scriptedPlugin struct {
	settingspb.SettingsPluginClient
	answer *settingspb.CommitSettingsResponse
	err    error
	frames []string
}

func (p *scriptedPlugin) CommitSettings(
	context.Context, ...grpc.CallOption,
) (settingspb.SettingsPlugin_CommitSettingsClient, error) {
	return &scriptedStream{plugin: p}, nil
}

type scriptedStream struct {
	grpc.ClientStream
	plugin *scriptedPlugin
}

func (s *scriptedStream) Send(request *settingspb.CommitSettingsRequest) error {
	frame := "proposal"
	if _, ok := request.GetPhase().(*settingspb.CommitSettingsRequest_Persisted); ok {
		frame = map[bool]string{false: "abort", true: "ack"}[request.GetPersisted()]
	}
	s.plugin.frames = append(s.plugin.frames, frame)
	return nil
}

func (s *scriptedStream) Recv() (*settingspb.CommitSettingsResponse, error) {
	return s.plugin.answer, s.plugin.err
}

func TestClientAbortsWhatItCannotPersistAndMapsOnlyThePluginsUnimplemented(t *testing.T) {
	good, encodeErr := ConvertInterfaceToAny("x")
	require.NoError(t, encodeErr)
	undecodable := &anypb.Any{TypeUrl: "type.googleapis.com/nope", Value: []byte{1}}
	failure := errors.New("disk unavailable")
	storage := status.Error(codes.Unimplemented, "the store lacks this operation") // persist's failure, not the plugin's
	for kind, table := range map[string]bool{"values": false, "table": true} {
		reply := func(value *anypb.Any) *settingspb.CommitSettingsResponse {
			echo := &settingspb.SettingsValues{Values: map[string]*anypb.Any{"image": value}}
			if table {
				echo = &settingspb.SettingsValues{Overrides: &settingspb.ConnectionOverrides{
					Connections: map[string]*settingspb.OverrideValues{"c1": {Values: echo.GetValues()}},
				}}
			}
			return &settingspb.CommitSettingsResponse{Phase: &settingspb.CommitSettingsResponse_Prepared{Prepared: echo}}
		}
		run := func(plugin *scriptedPlugin, persistErr error) (bool, error) {
			client, persisted := &Client{client: plugin}, false
			var err error
			if table {
				_, err = client.CommitOverrides(t.Context(), pkgsettings.Overrides{"c1": {"image": "x"}},
					func(pkgsettings.Overrides) error { persisted = true; return persistErr })
			} else {
				_, err = client.CommitSettings(t.Context(), map[string]any{"image": "x"},
					func(map[string]any) error { persisted = true; return persistErr })
			}
			return persisted, err
		}
		t.Run(kind, func(t *testing.T) {
			plugin := &scriptedPlugin{answer: reply(undecodable)}
			persisted, err := run(plugin, nil)
			require.Error(t, err)
			require.False(t, persisted, "an echo that cannot be decoded is not persisted")
			require.Equal(t, []string{"proposal", "abort"}, plugin.frames)

			plugin = &scriptedPlugin{answer: reply(good)}
			persisted, err = run(plugin, failure)
			require.ErrorIs(t, err, failure)
			require.True(t, persisted)
			require.Equal(t, []string{"proposal", "abort"}, plugin.frames)

			plugin = &scriptedPlugin{answer: reply(good)}
			_, err = run(plugin, storage)
			require.Equal(t, storage, err, "an Unimplemented that persist returned is its failure, unchanged")
			require.Equal(t, []string{"proposal", "abort"}, plugin.frames)

			plugin = &scriptedPlugin{err: status.Error(codes.Unimplemented, "no such method")}
			persisted, err = run(plugin, nil)
			require.False(t, persisted)
			require.Equal(t, []string{"proposal"}, plugin.frames)
			if table {
				require.ErrorIs(t, err, ErrOverridesUnsupported, "the plugin's own Unimplemented is the sentinel")
			} else {
				require.Equal(t, codes.Unimplemented, status.Code(err), "only a table commit maps it")
			}
		})
	}
}
