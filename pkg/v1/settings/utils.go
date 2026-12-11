package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	grpcproto "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/omniviewdev/plugin-sdk/settings"

	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
)

// SettingTypeToProtoType maps known types and uses text for unknown values.
func SettingTypeToProtoType(t settings.SettingType) settingspb.SettingType {
	switch t {
	case settings.Text:
		return settingspb.SettingType_SETTING_TYPE_TEXT
	case settings.Select:
		return settingspb.SettingType_SETTING_TYPE_SELECT
	case settings.MultiSelect:
		return settingspb.SettingType_SETTING_TYPE_MULTI_SELECT
	case settings.Integer:
		return settingspb.SettingType_SETTING_TYPE_INTEGER
	case settings.Float:
		return settingspb.SettingType_SETTING_TYPE_FLOAT
	case settings.Toggle:
		return settingspb.SettingType_SETTING_TYPE_TOGGLE
	case settings.Color:
		return settingspb.SettingType_SETTING_TYPE_COLOR
	case settings.DateTime:
		return settingspb.SettingType_SETTING_TYPE_DATETIME
	case settings.Password:
		return settingspb.SettingType_SETTING_TYPE_PASSWORD
	}
	return settingspb.SettingType_SETTING_TYPE_TEXT
}

// ProtoTypeToSettingType maps known wire types and uses text for unknown values.
func ProtoTypeToSettingType(t settingspb.SettingType) settings.SettingType {
	switch t {
	case settingspb.SettingType_SETTING_TYPE_TEXT:
		return settings.Text
	case settingspb.SettingType_SETTING_TYPE_SELECT:
		return settings.Select
	case settingspb.SettingType_SETTING_TYPE_MULTI_SELECT:
		return settings.MultiSelect
	case settingspb.SettingType_SETTING_TYPE_INTEGER:
		return settings.Integer
	case settingspb.SettingType_SETTING_TYPE_FLOAT:
		return settings.Float
	case settingspb.SettingType_SETTING_TYPE_TOGGLE:
		return settings.Toggle
	case settingspb.SettingType_SETTING_TYPE_COLOR:
		return settings.Color
	case settingspb.SettingType_SETTING_TYPE_DATETIME:
		return settings.DateTime
	case settingspb.SettingType_SETTING_TYPE_PASSWORD:
		return settings.Password
	}
	return settings.Text
}

// ConvertInterfaceToAny wraps the JSON representation in a protobuf bytes value.
// It returns protobuf encoding errors; JSON-unsupported inputs encode empty bytes.
func ConvertInterfaceToAny(v any) (*anypb.Any, error) {
	anyValue := &anypb.Any{}
	bytes, _ := json.Marshal(v)
	bytesValue := &wrapperspb.BytesValue{
		Value: bytes,
	}
	err := anypb.MarshalFrom(anyValue, bytesValue, grpcproto.MarshalOptions{})
	return anyValue, err
}

// ConvertAnyToInterface decodes wrapped JSON; JSON numbers become float64 values.
func ConvertAnyToInterface(anyValue *anypb.Any) (any, error) {
	var value any
	bytesValue := &wrapperspb.BytesValue{}
	err := anypb.UnmarshalTo(anyValue, bytesValue, grpcproto.UnmarshalOptions{})
	if err != nil {
		return value, err
	}
	uErr := json.Unmarshal(bytesValue.GetValue(), &value)
	if uErr != nil {
		return value, uErr
	}
	return value, nil
}

// ToProtoSettingFileSelection preserves nil and shares the extension slice with its input.
func ToProtoSettingFileSelection(s *settings.SettingFileSelection) *settingspb.SettingFileSelection {
	if s == nil {
		return nil
	}

	return &settingspb.SettingFileSelection{
		Enabled:      s.Enabled,
		AllowFolders: s.AllowFolders,
		Extensions:   s.Extensions,
		Multiple:     s.Multiple,
		Relative:     s.Relative,
		DefaultPath:  s.DefaultPath,
	}
}

// FromProtoSettingFileSelection preserves nil and shares the wire extension slice.
func FromProtoSettingFileSelection(s *settingspb.SettingFileSelection) *settings.SettingFileSelection {
	if s == nil {
		return nil
	}

	return &settings.SettingFileSelection{
		Enabled:      s.GetEnabled(),
		AllowFolders: s.GetAllowFolders(),
		Extensions:   s.GetExtensions(),
		Multiple:     s.GetMultiple(),
		Relative:     s.GetRelative(),
		DefaultPath:  s.GetDefaultPath(),
	}
}

// ToProtoSetting encodes metadata without a validator and returns nil on encoding failure.
// Password types always carry sensitive metadata.
func ToProtoSetting(s settings.Setting) *settingspb.Setting {
	options := make([]*settingspb.SettingOption, 0, len(s.Options))
	for _, o := range s.Options {
		value, err := ConvertInterfaceToAny(o.Value)
		if err != nil {
			return nil
		}

		options = append(options, &settingspb.SettingOption{
			Label:       o.Label,
			Description: o.Description,
			Value:       value,
		})
	}

	value, err := ConvertInterfaceToAny(s.Value)
	if err != nil {
		return nil
	}
	defaultValue, err := ConvertInterfaceToAny(s.Default)
	if err != nil {
		return nil
	}

	return &settingspb.Setting{
		Id:              s.ID,
		Label:           s.Label,
		Description:     s.Description,
		Type:            SettingTypeToProtoType(s.Type),
		Value:           value,
		Default:         defaultValue,
		Options:         options,
		FileSelection:   ToProtoSettingFileSelection(s.FileSelection),
		DevOnly:         s.DevOnly,
		Sensitive:       grpcproto.Bool(s.Sensitive || s.Type == settings.Password),
		RequiresRestart: s.RequiresRestart,
		PendingRestart:  s.PendingRestart,
		// Clamped: the flag never travels for a setting that cannot be overridden.
		ConnectionOverridable: s.Overridable(),
		Effects:               effectsToProto(s.Effects),
		NativeManaged:         s.NativeManaged,
	}
}

// FromProtoSetting decodes metadata without restoring executable validators.
// Invalid values yield a sensitive zero setting; absent sensitivity metadata stays private.
func FromProtoSetting(s *settingspb.Setting) settings.Setting {
	invalid := settings.Setting{Sensitive: true, NativeManaged: s.GetNativeManaged()}
	options := make([]settings.SettingOption, 0, len(s.GetOptions()))
	for _, o := range s.GetOptions() {
		value, err := ConvertAnyToInterface(o.GetValue())
		if err != nil {
			return invalid
		}
		options = append(options, settings.SettingOption{
			Label:       o.GetLabel(),
			Description: o.GetDescription(),
			Value:       value,
		})
	}
	value, err := ConvertAnyToInterface(s.GetValue())
	if err != nil {
		return invalid
	}
	var defaultValue any
	if s.GetDefault() != nil {
		defaultValue, err = ConvertAnyToInterface(s.GetDefault())
		if err != nil {
			return invalid
		}
	}
	setting := settings.Setting{
		ID:              s.GetId(),
		Label:           s.GetLabel(),
		Description:     s.GetDescription(),
		Type:            ProtoTypeToSettingType(s.GetType()),
		Value:           value,
		Default:         defaultValue,
		Options:         options,
		FileSelection:   FromProtoSettingFileSelection(s.GetFileSelection()),
		DevOnly:         s.GetDevOnly(),
		RequiresRestart: s.GetRequiresRestart(),
		PendingRestart:  s.GetPendingRestart(),
		// Missing sensitivity metadata is legacy/unknown, never explicit public.
		Sensitive: s.Sensitive == nil || s.GetSensitive() ||
			s.GetType() == settingspb.SettingType_SETTING_TYPE_PASSWORD,
		ConnectionOverridable: s.GetConnectionOverridable(),
		Effects:               effectsFromProto(s.GetEffects()),
		NativeManaged:         s.GetNativeManaged(),
	}
	// Whatever the sender says, the flag holds only where ToProtoSetting would send it.
	setting.ConnectionOverridable = setting.Overridable()
	return setting
}

func encodeValues(values map[string]any) (*settingspb.SettingsValues, error) {
	encoded := &settingspb.SettingsValues{Values: make(map[string]*anypb.Any, len(values))}
	for id, value := range values {
		wire, err := ConvertInterfaceToAny(value)
		if err != nil {
			return nil, err
		}
		encoded.Values[id] = wire
	}
	return encoded, nil
}

func decodeValues(encoded *settingspb.SettingsValues) (map[string]any, error) {
	return decodeEach(encoded.GetValues(), ConvertAnyToInterface)
}

func decodeEach(wire map[string]*anypb.Any, decode func(*anypb.Any) (any, error)) (map[string]any, error) {
	values := make(map[string]any, len(wire))
	for id, raw := range wire {
		value, err := decode(raw)
		if err != nil {
			return nil, err
		}
		values[id] = value
	}
	return values, nil
}

func encodeOverrides(table settings.Overrides) (*settingspb.SettingsValues, error) {
	connections := make(map[string]*settingspb.OverrideValues, len(table))
	for conn, values := range table {
		encoded, err := encodeValues(values)
		if err != nil {
			return nil, err
		}
		connections[conn] = &settingspb.OverrideValues{Values: encoded.GetValues()}
	}
	return &settingspb.SettingsValues{Overrides: &settingspb.ConnectionOverrides{Connections: connections}}, nil
}

// decodeOverrides reads the table of a proposal or a prepared reply, its values with decodeExact. A message without
// one has no table to read, and one over the limits is refused before any value is decoded.
func decodeOverrides(encoded *settingspb.SettingsValues) (settings.Overrides, error) {
	wire := encoded.GetOverrides()
	if wire == nil {
		return nil, ErrOverridesUnsupported
	}
	if n := len(wire.GetConnections()); n > settings.MaxOverrideConnections {
		return nil, fmt.Errorf("overrides name %d connections, over the limit of %d", n, settings.MaxOverrideConnections)
	}
	if n := grpcproto.Size(wire); n > settings.MaxOverridesBytes {
		return nil, fmt.Errorf("overrides are %d bytes, over the limit of %d", n, settings.MaxOverridesBytes)
	}
	table := make(settings.Overrides, len(wire.GetConnections()))
	for conn, entry := range wire.GetConnections() {
		values, err := decodeEach(entry.GetValues(), decodeExact)
		if err != nil {
			return nil, err
		}
		table[conn] = values
	}
	return table, nil
}

// decodeExact is ConvertAnyToInterface for the values of a table: JSON numbers stay json.Number, so that an integer
// a float64 would round arrives exactly.
func decodeExact(anyValue *anypb.Any) (any, error) {
	bytesValue := &wrapperspb.BytesValue{}
	if err := anypb.UnmarshalTo(anyValue, bytesValue, grpcproto.UnmarshalOptions{}); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(bytesValue.GetValue()))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return value, nil
}

func effectsToProto(effects []settings.Effect) []string {
	if len(effects) == 0 {
		return nil
	}
	out := make([]string, len(effects))
	for i, effect := range effects {
		out[i] = string(effect)
	}
	return out
}

func effectsFromProto(effects []string) []settings.Effect {
	if len(effects) == 0 {
		return nil
	}
	out := make([]settings.Effect, len(effects))
	for i, effect := range effects {
		out[i] = settings.Effect(effect)
	}
	return out
}
