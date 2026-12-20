package settings

import (
	"cmp"
	"context"
	"slices"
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
	GetSetting(id string) (settings.Setting, error)

	// GetSettingValue returns the value of the setting by ID
	GetSettingValue(id string) (any, error)
	ValidateSetting(id string, value any) (settings.ValidationResult, error)

	// CommitSettings validates once and publishes only after persistence succeeds.
	// Unlike the base provider, persistence keys are opaque plugin setting IDs,
	// matching ListSettings and the host's stored values used for hydration.
	CommitSettings(ctx context.Context, values map[string]any, persist settings.PersistFunc) (settings.CommitResult, error)
}

// CategoryLister is implemented by providers that expose ordered settings pages.
// It is optional: the server answers Unimplemented when a Provider lacks it, and
// hosts then fall back to ListSettings.
type CategoryLister interface {
	// ListCategories returns the plugin's pages in declared order (Order, then ID).
	// The result is owned by the caller.
	ListCategories() ([]settings.Category, error)
}

type provider struct {
	base settings.Provider
	// pages is the declared page layout; nil means the store's categories are the pages.
	pages []settings.Category
}

var _ OverridesCommitter = (*provider)(nil)
var _ CategoryLister = (*provider)(nil)

// NewProviderWrapper wraps the settings provider to allow for the scoped
// semantics of using the same setting provider for the core and for the
// plugins
//
// TODO - this is a bit messy and should be refactored. It'll do for now,
// as we're just trying to get the plugin system working for the time being.
func NewProviderWrapper(base settings.Provider) Provider {
	return &provider{base: base}
}

// NewProviderWrapperWithPages wraps a provider whose single "plugin" store category
// holds every setting of the plugin, while pages declares how those settings are
// laid out. Page settings are resolved against the live store by ID, so setting IDs
// and stored values are independent of the page layout.
func NewProviderWrapperWithPages(base settings.Provider, pages []settings.Category) Provider {
	return &provider{base: base, pages: slices.Clone(pages)}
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

func (p *provider) ListCategories() ([]settings.Category, error) {
	store := p.base.ListSettings()
	if p.pages == nil {
		return store.OrderedCategories(), nil
	}
	live := store[LegacyCategoryID].Settings
	out := make([]settings.Category, len(p.pages))
	for i := range p.pages {
		page := p.pages[i].Clone()
		page.Settings = make(map[string]settings.Setting, len(p.pages[i].Settings))
		for id := range p.pages[i].Settings {
			if s, ok := live[id]; ok {
				page.Settings[id] = s
			}
		}
		out[i] = page
	}
	slices.SortStableFunc(out, func(a, b settings.Category) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), strings.Compare(a.ID, b.ID))
	})
	return out, nil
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
