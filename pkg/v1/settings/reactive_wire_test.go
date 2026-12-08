package settings_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	grpcproto "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/settings"
	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	base "github.com/omniviewdev/plugin-sdk/settings"
)

// Wire contract of reactive settings. Both additions are new optional fields, so a plugin built on
// the previous SDK and a host built on the previous SDK keep talking to a current peer.

func TestWireFieldNumbersArePinned(t *testing.T) {
	setting := (&settingspb.Setting{}).ProtoReflect().Descriptor().Fields()
	require.EqualValues(t, 14, setting.ByName("effects").Number())
	require.True(t, setting.ByName("effects").IsList())
	values := (&settingspb.SettingsValues{}).ProtoReflect().Descriptor().Fields()
	require.EqualValues(t, 3, values.ByName("baseline").Number())
}

func TestEffectsRoundTripAndLegacyMetadataDeclaresNone(t *testing.T) {
	declared := base.Setting{ID: "paths", Type: base.Text, Default: []string{"a"}, Effects: []base.Effect{base.EffectConnectionDiscovery}}
	wire := settings.ToProtoSetting(declared)
	require.Equal(t, []string{"connections.discovery"}, wire.GetEffects())
	require.Equal(t, declared.Effects, settings.FromProtoSetting(wire).Effects)

	// What a plugin built before the field sends: the same message without tag 14.
	legacy := grpcproto.Clone(wire).(*settingspb.Setting)
	legacy.Effects = nil
	encoded, err := grpcproto.Marshal(legacy)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "connections.discovery")
	decoded := &settingspb.Setting{}
	require.NoError(t, grpcproto.Unmarshal(encoded, decoded))
	require.Empty(t, settings.FromProtoSetting(decoded).Effects)

}

// previousDescriptor is the settings messages as a peer built before this change knows them: no Setting.effects and no
// SettingsValues.baseline.
func previousDescriptor(t *testing.T, message string) protoreflect.MessageDescriptor {
	t.Helper()
	file := protodesc.ToFileDescriptorProto(settingspb.File_proto_v1_settings_settings_proto)
	for _, m := range file.MessageType {
		kept := m.Field[:0]
		for _, f := range m.Field {
			if (m.GetName() == "Setting" && f.GetName() == "effects") || (m.GetName() == "SettingsValues" && f.GetName() == "baseline") {
				continue
			}
			kept = append(kept, f)
		}
		m.Field = kept
	}
	old, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	found := old.Messages().ByName(protoreflect.Name(message))
	require.NotNil(t, found)
	return found
}

// A peer from before the change decodes what a current peer sends, keeps the new fields as unknown ones and sends them on intact.
func TestPreviousPeerSkipsTheNewFieldsAndKeepsThem(t *testing.T) {
	setting := settings.ToProtoSetting(base.Setting{ID: "paths", Type: base.Text, Default: []string{"a"}, Effects: []base.Effect{base.EffectConnectionDiscovery}})
	encoded, err := grpcproto.Marshal(setting)
	require.NoError(t, err)
	old := dynamicpb.NewMessage(previousDescriptor(t, "Setting"))
	require.NoError(t, grpcproto.Unmarshal(encoded, old))
	require.Equal(t, "paths", old.Get(old.Descriptor().Fields().ByName("id")).String())
	require.NotEmpty(t, old.GetUnknown(), "effects (14) is carried as an unknown field")
	again, err := grpcproto.Marshal(old)
	require.NoError(t, err)
	roundTrip := &settingspb.Setting{}
	require.NoError(t, grpcproto.Unmarshal(again, roundTrip))
	require.Equal(t, []string{"connections.discovery"}, roundTrip.GetEffects())

	values := &settingspb.SettingsValues{Baseline: true}
	encodedValues, err := grpcproto.Marshal(values)
	require.NoError(t, err)
	oldValues := dynamicpb.NewMessage(previousDescriptor(t, "SettingsValues"))
	require.NoError(t, grpcproto.Unmarshal(encodedValues, oldValues))
	require.NotEmpty(t, oldValues.GetUnknown(), "baseline (3) is carried as an unknown field")
}

type told struct {
	mu   sync.Mutex
	sets []base.ChangeSet
}

func (r *told) record(_ context.Context, set base.ChangeSet) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sets = append(r.sets, set)
}

func (r *told) all() []base.ChangeSet {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]base.ChangeSet(nil), r.sets...)
}

func reactiveFixture(t *testing.T) (*settings.Client, settingspb.SettingsPluginClient, base.Provider, *told) {
	t.Helper()
	provider := base.NewProvider(base.ProviderOpts{
		PluginID: "fixture",
		PluginSettings: []base.Category{{ID: "plugin", Settings: map[string]base.Setting{
			"paths": {ID: "paths", Type: base.Text, Default: []string{"a"}},
			"theme": {ID: "theme", Type: base.Text, Default: "light"},
		}}},
	})
	t.Cleanup(func() { _ = provider.(interface{ Close() error }).Close() })
	recorder := &told{}
	cancel := provider.Subscribe(base.Keys("paths"), recorder.record)
	t.Cleanup(cancel)
	client, raw := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	return client, raw, provider, recorder
}

func flushProvider(t *testing.T, p base.Provider) {
	t.Helper()
	require.NoError(t, p.(interface{ Flush(context.Context) error }).Flush(t.Context()))
}

func TestHostCommitReachesPluginSubscribersWithOldAndNew(t *testing.T) {
	client, _, provider, recorder := reactiveFixture(t)

	_, err := client.CommitSettings(t.Context(), map[string]any{"theme": "dark"}, func(map[string]any) error { return nil })
	require.NoError(t, err)
	result, err := client.CommitSettings(t.Context(), map[string]any{"paths": []string{"a", "b"}}, func(map[string]any) error { return nil })
	require.NoError(t, err)
	require.True(t, result.Applied)
	flushProvider(t, provider)

	sets := recorder.all()
	require.Len(t, sets, 1, "only the subscriber of paths is told, and only about paths")
	change, ok := sets[0].Get("paths")
	require.True(t, ok)
	require.Equal(t, []string{"a"}, change.Old)
	require.Equal(t, []any{"a", "b"}, toAnySlice(change.New))
	require.Equal(t, []string{"paths"}, sets[0].Keys())
}

func toAnySlice(v any) []any {
	switch typed := v.(type) {
	case []any:
		return typed
	case []string:
		out := make([]any, len(typed))
		for i, s := range typed {
			out[i] = s
		}
		return out
	}
	return nil
}

func TestBaselineCommitIsStoredButTellsNoSubscriber(t *testing.T) {
	client, _, provider, recorder := reactiveFixture(t)

	_, err := client.CommitSettings(base.WithBaseline(t.Context()), map[string]any{"paths": []string{"stored"}}, func(map[string]any) error { return nil })
	require.NoError(t, err)
	flushProvider(t, provider)

	value, err := provider.GetSettingValue("paths")
	require.NoError(t, err)
	require.Equal(t, []string{"stored"}, toStrings(toAnySlice(value)))
	require.Empty(t, recorder.all())
}

func toStrings(in []any) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i], _ = v.(string)
	}
	return out
}

// A host built before the field sends no baseline flag: its start-up commit is an ordinary change, and
// the plugin tells its subscribers once. The commit still works.
func TestHostWithoutBaselineFlagIsAnOrdinaryChange(t *testing.T) {
	_, raw, provider, recorder := reactiveFixture(t)

	stream, err := raw.CommitSettings(t.Context())
	require.NoError(t, err)
	proposal := &settingspb.SettingsValues{Values: commitValues(t, "x").GetValues()}
	delete(proposal.Values, "name")
	encoded, err := settings.ConvertInterfaceToAny([]string{"legacy"})
	require.NoError(t, err)
	proposal.Values["paths"] = encoded
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{Phase: &settingspb.CommitSettingsRequest_Proposal{Proposal: proposal}}))
	prepared, err := stream.Recv()
	require.NoError(t, err)
	require.NotNil(t, prepared.GetPrepared())
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{Phase: &settingspb.CommitSettingsRequest_Persisted{Persisted: true}}))
	result, err := stream.Recv()
	require.NoError(t, err)
	require.True(t, result.GetResult().GetApplied())
	flushProvider(t, provider)

	require.Len(t, recorder.all(), 1)
}
