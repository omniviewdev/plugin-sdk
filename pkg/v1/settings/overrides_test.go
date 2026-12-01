package settings_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/settings"
	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	base "github.com/omniviewdev/plugin-sdk/settings"
)

// overridable is a plugin provider with two settings that connections may override and one they may not.
func overridable() base.Provider {
	return base.NewProvider(base.ProviderOpts{PluginID: "fixture", PluginSettings: []base.Category{{
		ID: "plugin", Settings: map[string]base.Setting{
			"image": {ID: "image", Type: base.Text, Default: "base", ConnectionOverridable: true},
			"count": {ID: "count", Type: base.Integer, Default: 1, ConnectionOverridable: true},
			"plain": {ID: "plain", Type: base.Text, Default: "x"},
		},
	}}})
}

func image(p base.Provider, conn string) string {
	value, _ := base.ForConnection(p, conn).GetString("image")
	return value
}

func TestCommitOverridesReplacesTheTableAfterPersistence(t *testing.T) {
	provider := overridable()
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	early := base.ForConnection(provider, "c1") // taken before any table exists
	var persisted base.Overrides
	table := base.Overrides{"c1": {"image": "a", "count": 7}, "c2": {"image": "b"}}
	result, err := client.CommitOverrides(t.Context(), table, func(echo base.Overrides) error {
		persisted = echo
		require.Equal(t, "base", image(provider, "c1"), "nothing is published while the host persists")
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, base.CommitResult{Committed: true, Applied: true}, result)
	require.Equal(t, base.Overrides{"c1": {"image": "a", "count": float64(7)}, "c2": {"image": "b"}}, persisted)
	value, err := early.GetString("image")
	require.NoError(t, err)
	require.Equal(t, "a", value, "a reader taken before the commit reads the new table")

	failure := errors.New("disk unavailable")
	_, err = client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "z"}},
		func(base.Overrides) error { return failure })
	require.ErrorIs(t, err, failure)
	require.Never(t, func() bool { return image(provider, "c1") != "a" }, 50*time.Millisecond, 5*time.Millisecond,
		"a failed persist leaves the old table in effect")

	_, err = client.CommitOverrides(t.Context(), base.Overrides{"c2": {"image": "c"}}, nil)
	require.NoError(t, err)
	require.Equal(t, "base", image(provider, "c1"), "the new table replaces the old one")
	require.Equal(t, "c", image(provider, "c2"))
}

func TestCommitOverridesRefusesAWholeTableBeforePersisting(t *testing.T) {
	provider := overridable()
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "kept"}}, nil)
	require.NoError(t, err)
	tooMany := base.Overrides{}
	for i := range 1025 {
		tooMany[strconv.Itoa(i)] = nil
	}
	for name, table := range map[string]base.Overrides{
		"not overridable": {"c1": {"image": "new"}, "c2": {"plain": "x"}},
		"unknown setting": {"c1": {"image": "new"}, "c2": {"nope": "x"}},
		"wrong type":      {"c1": {"image": "new"}, "c2": {"count": "x"}},
		"long connection": {"c1": {"image": "new"}, strings.Repeat("c", 257): {"image": "x"}},
		"too many":        tooMany,
	} {
		t.Run(name, func(t *testing.T) {
			_, commitErr := client.CommitOverrides(t.Context(), table, func(base.Overrides) error {
				t.Error("persisted a refused table")
				return nil
			})
			require.Equal(t, codes.InvalidArgument, status.Code(commitErr))
			require.Equal(t, "kept", image(provider, "c1"), "no entry of a refused table is applied")
		})
	}
}

func TestCommitOverridesReportsDurableDisconnectAsUncertainSuccess(t *testing.T) {
	client, _ := commitClient(t, &disconnectCommitServer{})
	persisted := false
	result, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "a"}}, func(base.Overrides) error {
		persisted = true
		return nil
	})
	require.NoError(t, err)
	require.True(t, persisted)
	require.Equal(t, base.CommitResult{Committed: true, Uncertain: true}, result)
}

// oldPlugin is a v0.27.0 plugin: its parser skips field 2 of SettingsValues, so the real server code sees a
// plugin-level proposal without values. The host's acknowledgement is recorded.
type oldPlugin struct {
	settingspb.UnimplementedSettingsPluginServer
	real *settings.SettingsPluginServer
	acks []bool
	done chan struct{}
}

func (o *oldPlugin) CommitSettings(stream settingspb.SettingsPlugin_CommitSettingsServer) error {
	defer close(o.done)
	return o.real.CommitSettings(oldParser{stream, o})
}

type oldParser struct {
	settingspb.SettingsPlugin_CommitSettingsServer
	plugin *oldPlugin
}

func (p oldParser) Recv() (*settingspb.CommitSettingsRequest, error) {
	request, err := p.SettingsPlugin_CommitSettingsServer.Recv()
	if proposal := request.GetProposal(); proposal != nil {
		proposal.Overrides = nil
	} else if err == nil {
		p.plugin.acks = append(p.plugin.acks, request.GetPersisted())
	}
	return request, err
}

func TestOldPluginCannotHoldOverrides(t *testing.T) {
	provider := overridable()
	old := &oldPlugin{
		real: &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)}, done: make(chan struct{}),
	}
	client, _ := commitClient(t, old)
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "a"}}, func(base.Overrides) error {
		t.Error("persisted a table the plugin cannot hold")
		return nil
	})
	require.ErrorIs(t, err, settings.ErrOverridesUnsupported)
	select {
	case <-old.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the plugin never saw the commit end")
	}
	require.Equal(t, []bool{false}, old.acks, "the plugin is told to abort")
	require.Equal(t, "base", image(provider, "c1"))
}

// oldHostCommit is a plugin-level commit as a v0.27.0 host sends it: its proposal knows field 1 only.
func oldHostCommit(t *testing.T, wire settingspb.SettingsPluginClient, image string) {
	t.Helper()
	value, err := settings.ConvertInterfaceToAny(image)
	require.NoError(t, err)
	stream, err := wire.CommitSettings(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{Phase: &settingspb.CommitSettingsRequest_Proposal{
		Proposal: &settingspb.SettingsValues{Values: map[string]*anypb.Any{"image": value}},
	}}))
	prepared, err := stream.Recv()
	require.NoError(t, err)
	require.Nil(t, prepared.GetPrepared().GetOverrides())
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{
		Phase: &settingspb.CommitSettingsRequest_Persisted{Persisted: true},
	}))
	result, err := stream.Recv()
	require.NoError(t, err)
	require.True(t, result.GetResult().GetApplied())
}

func TestOldHostCommitsPluginLevelValuesAndLeavesTheTableAlone(t *testing.T) {
	provider := overridable()
	client, wire := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	oldHostCommit(t, wire, "plugin")
	require.Equal(t, "plugin", image(provider, "c1"), "no table was sent: connections read the plugin-level value")
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "a"}}, nil)
	require.NoError(t, err)
	oldHostCommit(t, wire, "plugin 2")
	require.Equal(t, "a", image(provider, "c1"), "a plugin-level commit never touches the table")
	require.Equal(t, "plugin 2", image(provider, "c2"))
}

func TestServerRefusesTablesItCannotCommit(t *testing.T) {
	provider := overridable()
	wrapper := settings.NewProviderWrapper(provider)
	value, err := settings.ConvertInterfaceToAny("new")
	require.NoError(t, err)
	_, wire := commitClient(t, &settings.SettingsPluginServer{Impl: wrapper})
	stream, err := wire.CommitSettings(t.Context())
	require.NoError(t, err)
	both := &settingspb.SettingsValues{
		Values: map[string]*anypb.Any{"image": value}, Overrides: &settingspb.ConnectionOverrides{},
	}
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{
		Phase: &settingspb.CommitSettingsRequest_Proposal{Proposal: both},
	}))
	_, err = stream.Recv()
	require.Equal(t, codes.InvalidArgument, status.Code(err), "values and a table in one proposal")
	require.Equal(t, "base", image(provider, "c1"))

	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: struct{ settings.Provider }{wrapper}})
	_, err = client.CommitOverrides(t.Context(), base.Overrides{}, nil)
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "a provider that holds no table")
}

func TestTableFieldIsUnknownToV027Parsers(t *testing.T) {
	file := protodesc.ToFileDescriptorProto(settingspb.File_proto_v1_settings_settings_proto)
	for _, message := range file.GetMessageType() {
		if message.GetName() == "SettingsValues" {
			message.Field = slices.DeleteFunc(message.GetField(), func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetNumber() == 2
			})
		}
	}
	desc, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	value, err := settings.ConvertInterfaceToAny("a")
	require.NoError(t, err)
	wire, err := proto.Marshal(&settingspb.SettingsValues{Overrides: &settingspb.ConnectionOverrides{
		Connections: map[string]*settingspb.OverrideValues{"c1": {Values: map[string]*anypb.Any{"image": value}}},
	}})
	require.NoError(t, err)
	old := dynamicpb.NewMessage(desc.Messages().ByName("SettingsValues"))
	require.NoError(t, proto.Unmarshal(wire, old))
	require.Zero(t, old.Get(old.Descriptor().Fields().ByName("values")).Map().Len())
	require.Equal(t, wire, []byte(old.GetUnknown()), "v0.27.0 keeps the table as unknown field 2 and reads no value")
}
