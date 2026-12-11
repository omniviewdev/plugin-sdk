package settings

import (
	"context"
	"strings"

	"github.com/omniviewdev/plugin-sdk/settings"
)

// Provider is the interface that must be implemented by the settings provider
// plugin implementations on either side of the RPC.
type Provider interface {
	// ListSettings returns the settings store
	ListSettings() map[string]settings.Setting

	// GetSetting returns the setting by ID. This ID should be in the form of a dot separated string
	// that represents the path to the setting. For example, "appearance.theme"
	// On the server, GetSetting returns the current value and validator in
	// the same snapshot as the access flag: legacy RPCs use that snapshot
	// rather than performing a second value or validation lookup.
	GetSetting(id string) (settings.Setting, error)

	// GetSettingValue returns the value of the setting by ID
	GetSettingValue(id string) (any, error)
	ValidateSetting(id string, value any) (settings.ValidationResult, error)

	// CommitSettings validates once and publishes only after persistence succeeds.
	// Unlike the base provider, persistence keys are opaque plugin setting IDs,
	// matching ListSettings and the host's stored values used for hydration.
	CommitSettings(ctx context.Context, values map[string]any, persist settings.PersistFunc) (settings.CommitResult, error)
}

type provider struct {
	base settings.Provider
}

var _ OverridesCommitter = (*provider)(nil)

// NewProviderWrapper wraps the settings provider to allow for the scoped
// semantics of using the same setting provider for the core and for the
// plugins
//
// TODO - this is a bit messy and should be refactored. It'll do for now,
// as we're just trying to get the plugin system working for the time being.
func NewProviderWrapper(base settings.Provider) Provider {
	return &provider{base: base}
}

func (p *provider) ListSettings() map[string]settings.Setting {
	store := p.base.ListSettings()
	// will always be at "plugin" key
	found, ok := store["plugin"]
	if !ok {
		return nil
	}
	return found.Settings
}

func (p *provider) GetSetting(id string) (settings.Setting, error) {
	return p.base.GetSetting(id)
}

func (p *provider) GetSettingValue(id string) (any, error) {
	return p.base.GetSettingValue(id)
}

func (p *provider) CommitSettings(
	ctx context.Context,
	values map[string]any,
	persist settings.PersistFunc,
) (settings.CommitResult, error) {
	var save settings.PersistFunc
	if persist != nil {
		save = func(normalized map[string]any) error {
			opaqueValues := make(map[string]any, len(normalized))
			for id, value := range normalized {
				opaqueValues[strings.TrimPrefix(id, "plugin.")] = value
			}
			return persist(opaqueValues)
		}
	}
	return p.base.CommitSettings(ctx, values, save)
}

// CommitOverrides forwards a whole-table commit to a base provider that holds one. Setting IDs stay opaque.
func (p *provider) CommitOverrides(
	ctx context.Context, table settings.Overrides, persist settings.OverridesPersistFunc,
) (settings.CommitResult, error) {
	base, ok := p.base.(settings.OverridesProvider)
	if !ok {
		return settings.CommitResult{}, ErrOverridesUnsupported
	}
	return base.CommitOverrides(ctx, table, persist)
}

func (p *provider) ValidateSetting(id string, value any) (settings.ValidationResult, error) {
	setting, err := p.base.GetSetting(id)
	if err != nil {
		return settings.ValidationResult{}, err
	}
	return setting.Validation(value), nil
}
