package settings

import (
	"encoding/hex"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"
)

// v026Wire is Setting{ID: "node_shell_image", Type: Text, DevOnly: true, ...} as v0.26.0 marshals it.
const v026Wire = "0a106e6f64655f7368656c6c5f696d61676512104e6f6465207368656c6c20696d6167651a1c496d616765206f662074" +
	"6865206e6f6465207368656c6c20706f642e2a440a2e747970652e676f6f676c65617069732e636f6d2f676f6f676c65" +
	"2e70726f746f6275662e427974657356616c756512120a102262757379626f783a312e33372e302232440a2e74797065" +
	"2e676f6f676c65617069732e636f6d2f676f6f676c652e70726f746f6275662e427974657356616c756512120a102262" +
	"757379626f783a312e33372e302248015000"

// previousSettingMessage is the Setting as a peer that only knows fields through lastField reads it.
func previousSettingMessage(t *testing.T, lastField int32) *dynamicpb.Message {
	t.Helper()
	file := protodesc.ToFileDescriptorProto(settingspb.File_proto_v1_settings_settings_proto)
	for _, message := range file.GetMessageType() {
		if message.GetName() == "Setting" {
			message.Field = slices.DeleteFunc(message.GetField(), func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetNumber() > lastField
			})
		}
	}
	desc, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	return dynamicpb.NewMessage(desc.Messages().ByName("Setting"))
}

func TestConnectionOverridableWireIsCompatibleWithV026(t *testing.T) {
	old, err := hex.DecodeString(v026Wire)
	require.NoError(t, err)
	var received settingspb.Setting
	require.NoError(t, proto.Unmarshal(old, &received))
	setting := FromProtoSetting(&received)
	assert.False(t, setting.Overridable(), "a v0.26.0 setting is not overridable")
	again, err := proto.Marshal(ToProtoSetting(setting))
	require.NoError(t, err)
	assert.Equal(t, old, again, "this version writes v0.26.0's bytes for it")

	setting.ConnectionOverridable = true
	flagged, err := proto.Marshal(ToProtoSetting(setting))
	require.NoError(t, err)
	assert.Equal(t, append(slices.Clone(old), 0x68, 0x01), flagged, "field 13 is the only addition")
	message := previousSettingMessage(t, 12)
	require.NoError(t, proto.Unmarshal(flagged, message))
	fields := message.Descriptor().Fields()
	assert.Equal(t, "node_shell_image", message.Get(fields.ByName("id")).String())
	assert.True(t, message.Get(fields.ByName("dev_only")).Bool())
	assert.Equal(t, []byte{0x68, 0x01}, []byte(message.GetUnknown()), "v0.26.0 keeps field 13 unread")
}

func TestNativeManagedSettingsWirePreservesOverridableAndLegacyPeers(t *testing.T) {
	ordinary := pkgsettings.Setting{ID: "picker_value", Default: "fixture", ConnectionOverridable: true}
	legacy, err := proto.Marshal(ToProtoSetting(ordinary))
	require.NoError(t, err)
	var received settingspb.Setting
	require.NoError(t, proto.Unmarshal(legacy, &received))
	assert.False(t, FromProtoSetting(&received).NativeManaged)

	ordinary.NativeManaged = true
	flagged, err := proto.Marshal(ToProtoSetting(ordinary))
	require.NoError(t, err)
	assert.Equal(t, append(slices.Clone(legacy), 0x78, 0x01), flagged)
	require.NoError(t, proto.Unmarshal(flagged, &received))
	native := FromProtoSetting(&received)
	assert.True(t, native.NativeManaged)
	assert.True(t, native.Overridable(), "trusted connection transactions must still work")
	assert.Equal(t, ordinary.Default, native.Default)

	previous := previousSettingMessage(t, 14)
	require.NoError(t, proto.Unmarshal(flagged, previous))
	fields := previous.Descriptor().Fields()
	assert.Equal(t, ordinary.ID, previous.Get(fields.ByName("id")).String())
	assert.True(t, previous.Get(fields.ByName("connection_overridable")).Bool())
	assert.Equal(t, []byte{0x78, 0x01}, []byte(previous.GetUnknown()))
}

func TestToProtoSettingClampsConnectionOverridable(t *testing.T) {
	wire := func(s pkgsettings.Setting) *settingspb.Setting {
		s.ConnectionOverridable = true
		return settingWireRoundTrip(t, ToProtoSetting(s))
	}
	assert.True(t, FromProtoSetting(wire(pkgsettings.Setting{})).ConnectionOverridable)
	for _, s := range []pkgsettings.Setting{{Sensitive: true}, {Type: pkgsettings.Password}, {RequiresRestart: true}} {
		assert.False(t, wire(s).GetConnectionOverridable(), "%+v", s)
	}
}

func TestFromProtoSettingClampsConnectionOverridable(t *testing.T) {
	flagged := func(change func(*settingspb.Setting)) bool {
		wire := ToProtoSetting(pkgsettings.Setting{})
		wire.ConnectionOverridable = true // whatever the sender says
		change(wire)
		return FromProtoSetting(wire).ConnectionOverridable
	}
	assert.True(t, flagged(func(*settingspb.Setting) {}))
	assert.False(t, flagged(func(w *settingspb.Setting) { w.Sensitive = proto.Bool(true) }))
	assert.False(t, flagged(func(w *settingspb.Setting) { w.Type = settingspb.SettingType_SETTING_TYPE_PASSWORD }))
	assert.False(t, flagged(func(w *settingspb.Setting) { w.RequiresRestart = true }))
	assert.False(t, flagged(func(w *settingspb.Setting) { w.Sensitive = nil }), "unclassified")
}
