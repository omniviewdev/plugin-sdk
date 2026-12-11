package settings_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/settings"
	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	base "github.com/omniviewdev/plugin-sdk/settings"
)

const nativeSettingID = "native.path"

func nativeFixture(native base.Setting) base.Provider {
	return base.NewProvider(base.ProviderOpts{PluginID: "fixture", PluginSettings: []base.Category{{
		ID: "plugin", Settings: map[string]base.Setting{
			"theme":         {ID: "theme", Type: base.Text, Default: "light", ConnectionOverridable: true},
			nativeSettingID: native,
		},
	}}})
}

func nativeClients(t *testing.T, provider settings.Provider) (legacy, trusted *settings.Client, raw settingspb.SettingsPluginClient) {
	t.Helper()
	conn := settingsWire(t, &settings.SettingsPluginServer{Impl: provider})
	client := func(allow bool) *settings.Client {
		p := &settings.SettingsPlugin{AllowNativeManaged: allow}
		c, err := p.GRPCClient(t.Context(), nil, conn)
		require.NoError(t, err)
		return c.(*settings.Client)
	}
	return client(false), client(true), settingspb.NewSettingsPluginClient(conn)
}

func TestNativeManagedSettingsRequireClientOptIn(t *testing.T) {
	var validations atomic.Int32
	provider := nativeFixture(base.Setting{
		ID: nativeSettingID, Type: base.Text, Default: "default path", NativeManaged: true,
		Validator: func(any) base.ValidationResult {
			validations.Add(1)
			return base.ValidationResult{Valid: true, Code: "native_path_valid"}
		},
	})
	legacy, trusted, raw := nativeClients(t, settings.NewProviderWrapper(provider))
	ctx := t.Context()
	native := map[string]any{nativeSettingID: "configured path"}
	result, err := trusted.CommitSettings(ctx, native, func(prepared map[string]any) error {
		require.Equal(t, native, prepared)
		return nil
	})
	require.NoError(t, err)
	require.True(t, result.Applied)
	schema := trusted.ListSettings()
	require.True(t, schema[nativeSettingID].NativeManaged)
	require.Equal(t, "default path", schema[nativeSettingID].Default)
	require.Equal(t, "configured path", schema[nativeSettingID].Value)
	field, err := trusted.GetSetting(nativeSettingID)
	require.NoError(t, err)
	require.True(t, field.NativeManaged)
	value, err := trusted.GetSettingValue(nativeSettingID)
	require.NoError(t, err)
	require.Equal(t, "configured path", value)
	validation, err := trusted.ValidateSetting(nativeSettingID, "input path")
	require.NoError(t, err)
	require.Equal(t, "native_path_valid", validation.Code)
	beforeLegacy := validations.Load()

	// All calls share a connection. Prior opt-in must not carry over to later requests.
	for _, versions := range [][]string{nil, {"0"}, {"2"}, {"1", "0"}, {"1", "1"}} {
		requestCtx := ctx
		if versions != nil {
			requestCtx = metadata.NewOutgoingContext(ctx, metadata.MD{"omniview-settings-native-managed": versions})
		}
		snapshot, listErr := raw.ListSettings(requestCtx, &emptypb.Empty{})
		require.NoError(t, listErr, "announcement %v", versions)
		require.NotContains(t, snapshot.GetSettings(), nativeSettingID)
		require.Contains(t, snapshot.GetSettings(), "theme")
	}
	_, err = legacy.GetSetting(nativeSettingID)
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = legacy.GetSettingValue(nativeSettingID)
	require.Equal(t, codes.NotFound, status.Code(err))
	_, err = legacy.ValidateSetting(nativeSettingID, "input path")
	require.Equal(t, codes.NotFound, status.Code(err))

	for _, attempt := range []struct {
		ctx    context.Context
		values map[string]any
	}{
		{ctx, map[string]any{nativeSettingID: "forged path"}},
		{ctx, map[string]any{"theme": "dark", nativeSettingID: "forged path"}},
		{base.WithBaseline(ctx), map[string]any{"theme": "dark", nativeSettingID: "forged path"}},
	} {
		result, err = legacy.CommitSettings(attempt.ctx, attempt.values, func(map[string]any) error {
			t.Error("legacy native commit reached persistence")
			return nil
		})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.False(t, result.Committed)
	}
	require.Equal(t, beforeLegacy, validations.Load(), "legacy calls must not run a native validator")
	field, err = legacy.GetSetting("theme")
	require.NoError(t, err)
	require.Equal(t, "light", field.Value, "mixed proposals must not partially apply")
	validation, err = legacy.ValidateSetting("theme", "dark")
	require.NoError(t, err)
	require.True(t, validation.Valid)
	for i, writeCtx := range []context.Context{base.WithBaseline(ctx), ctx} {
		want := []string{"stored theme", "edited theme"}[i]
		result, err = legacy.CommitSettings(writeCtx, map[string]any{"theme": want}, func(prepared map[string]any) error {
			require.Equal(t, map[string]any{"theme": want}, prepared)
			return nil
		})
		require.NoError(t, err)
		require.True(t, result.Applied)
		value, err = legacy.GetSettingValue("theme")
		require.NoError(t, err)
		require.Equal(t, want, value)
	}
	value, err = trusted.GetSettingValue(nativeSettingID)
	require.NoError(t, err)
	require.Equal(t, "configured path", value)
}

func TestNativeManagedOverridesRequireClientOptIn(t *testing.T) {
	provider := nativeFixture(base.Setting{
		ID: nativeSettingID, Type: base.Text, Default: "default path", NativeManaged: true, ConnectionOverridable: true,
	})
	legacy, trusted, _ := nativeClients(t, settings.NewProviderWrapper(provider))
	ctx := t.Context()
	reconcile := base.Overrides{"profile": {"theme": "dark"}}
	refuse := func(proposal base.Overrides) {
		t.Helper()
		result, err := legacy.CommitOverrides(ctx, proposal, func(base.Overrides) error {
			t.Error("legacy replacement reached persistence")
			return nil
		})
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
		require.False(t, result.Committed)
	}

	// A fresh plugin cannot infer that no native entry is saved by checking its in-memory table.
	refuse(reconcile)
	table := base.Overrides{"profile": {nativeSettingID: "approved path", "theme": "dark"}}
	result, err := trusted.CommitOverrides(ctx, table, func(prepared base.Overrides) error {
		require.Equal(t, table, prepared)
		return nil
	})
	require.NoError(t, err)
	require.True(t, result.Applied)
	value, revision, ok := base.ConnectionOverride(provider, "profile", nativeSettingID)
	require.True(t, ok)
	require.Equal(t, "approved path", value)

	refuse(base.Overrides{"profile": {nativeSettingID: "forged path"}})
	refuse(reconcile)
	refuse(base.Overrides{"profile": {}})
	refuse(nil)
	kept, keptRevision, ok := base.ConnectionOverride(provider, "profile", nativeSettingID)
	require.True(t, ok)
	require.Equal(t, value, kept)
	require.Equal(t, revision, keptRevision)

	result, err = trusted.CommitOverrides(ctx, nil, func(prepared base.Overrides) error {
		require.Empty(t, prepared)
		return nil
	})
	require.NoError(t, err)
	require.True(t, result.Applied)
	_, _, ok = base.ConnectionOverride(provider, "profile", nativeSettingID)
	require.False(t, ok)
}

// reclassifyingAdapter makes a schema change land after the RPC's preflight but
// before the provider acquires its transaction lock.
type reclassifyingAdapter struct {
	settings.Provider
	settings.OverridesCommitter
	reclassify func() error
}

func (a reclassifyingAdapter) CommitSettings(ctx context.Context, values map[string]any, persist base.PersistFunc) (base.CommitResult, error) {
	if err := a.reclassify(); err != nil {
		return base.CommitResult{}, err
	}
	return a.Provider.CommitSettings(ctx, values, persist)
}

func (a reclassifyingAdapter) CommitOverrides(ctx context.Context, table base.Overrides, persist base.OverridesPersistFunc) (base.CommitResult, error) {
	if err := a.reclassify(); err != nil {
		return base.CommitResult{}, err
	}
	return a.OverridesCommitter.CommitOverrides(ctx, table, persist)
}

func TestNativeManagedReclassificationRejectsLegacyTransactions(t *testing.T) {
	for _, override := range []bool{false, true} {
		name := "plugin level"
		if override {
			name = "whole table"
		}
		t.Run(name, func(t *testing.T) {
			field := base.Setting{ID: nativeSettingID, Type: base.Text, Default: "kept", ConnectionOverridable: true}
			provider := nativeFixture(field)
			wrapper := settings.NewProviderWrapper(provider)
			legacy, _ := commitClient(t, &settings.SettingsPluginServer{Impl: reclassifyingAdapter{
				Provider: wrapper, OverridesCommitter: wrapper.(settings.OverridesCommitter),
				reclassify: func() error {
					field.NativeManaged = true
					return provider.RegisterSetting("plugin", field)
				},
			}})
			if override {
				_, err := legacy.CommitOverrides(t.Context(), base.Overrides{"profile": {"theme": "dark"}}, func(base.Overrides) error {
					t.Error("replacement of reclassified table reached persistence")
					return nil
				})
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
				value, err := base.ForConnection(provider, "profile").GetSettingValue("theme")
				require.NoError(t, err)
				require.Equal(t, "light", value)
			} else {
				_, err := legacy.CommitSettings(t.Context(), map[string]any{nativeSettingID: "forged path"}, func(map[string]any) error {
					t.Error("write to reclassified field reached persistence")
					return nil
				})
				require.Equal(t, codes.InvalidArgument, status.Code(err))
				value, err := provider.GetSettingValue(nativeSettingID)
				require.NoError(t, err)
				require.Equal(t, "kept", value)
			}
		})
	}
}

type reclassifyingReadAdapter struct {
	settings.Provider
	reclassify func() error
}

func (a reclassifyingReadAdapter) GetSetting(id string) (base.Setting, error) {
	checked, err := a.Provider.GetSetting(id)
	if err == nil && id == nativeSettingID && !checked.NativeManaged {
		// The provider's ordinary snapshot is already captured. Any subsequent
		// value or validation lookup will see a different, native field.
		err = a.reclassify()
	}
	return checked, err
}

func TestNativeManagedReadsUseCheckedSnapshotThroughAdapter(t *testing.T) {
	const ordinaryValue, nativeValue = "ordinary value", "native value"
	for _, method := range []string{"value", "validation"} {
		t.Run(method, func(t *testing.T) {
			var nativeValidations atomic.Int32
			provider := nativeFixture(base.Setting{
				ID: nativeSettingID, Type: base.Text, Default: ordinaryValue,
				Validator: func(any) base.ValidationResult {
					return base.ValidationResult{Valid: true, Code: "ordinary_validation"}
				},
			})
			legacy, trusted, _ := nativeClients(t, reclassifyingReadAdapter{
				Provider: settings.NewProviderWrapper(provider),
				reclassify: func() error {
					return provider.RegisterSetting("plugin", base.Setting{
						ID: nativeSettingID, Type: base.Select, Default: nativeValue, NativeManaged: true,
						Validator: func(any) base.ValidationResult {
							nativeValidations.Add(1)
							return base.ValidationResult{Valid: true, Code: "native_validation"}
						},
					})
				},
			})
			switch method {
			case "value":
				value, err := legacy.GetSettingValue(nativeSettingID)
				require.NoError(t, err)
				require.Equal(t, ordinaryValue, value)
				value, err = trusted.GetSettingValue(nativeSettingID)
				require.NoError(t, err)
				require.Equal(t, nativeValue, value)
				_, err = legacy.GetSettingValue(nativeSettingID)
				require.Equal(t, codes.NotFound, status.Code(err))
			case "validation":
				result, err := legacy.ValidateSetting(nativeSettingID, ordinaryValue)
				require.NoError(t, err)
				require.Equal(t, "ordinary_validation", result.Code)
				require.Zero(t, nativeValidations.Load(), "legacy validation must not invoke the native callback")
				result, err = trusted.ValidateSetting(nativeSettingID, nativeValue)
				require.NoError(t, err)
				require.Equal(t, "native_validation", result.Code)
			}
		})
	}
}
