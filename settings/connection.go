package settings

import (
	"context"
	"errors"
	"strings"
	"unicode"
)

const maxOverrideConnections, maxConnectionIDBytes = 1024, 256

// Overrides is the complete table of per-connection values: connection ID, then setting ID.
type Overrides map[string]map[string]any

// Reader reads setting values by the IDs Provider uses.
type Reader interface {
	GetSettingValue(id string) (any, error)
	GetString(id string) (string, error)
	GetStringSlice(id string) ([]string, error)
	GetInt(id string) (int, error)
	GetIntSlice(id string) ([]int, error)
	GetFloat(id string) (float64, error)
	GetFloatSlice(id string) ([]float64, error)
	GetBool(id string) (bool, error)
}

// OverridesProvider is implemented by the provider NewProvider returns.
type OverridesProvider interface {
	ForConnection(connectionID string) Reader
	// CommitOverrides replaces the whole table with values normalized and validated like plugin-level
	// ones. Only if persist succeeds is it published; persist must neither retain nor modify the table.
	CommitOverrides(ctx context.Context, table Overrides, persist func(Overrides) error) (CommitResult, error)
}

// ForConnection reads settings as one connection sees them: its own value when the setting allows
// overrides and it holds one, else the plugin-level value (the default until changed), as p alone would.
func ForConnection(p Provider, connectionID string) Reader {
	if op, ok := p.(OverridesProvider); ok {
		return op.ForConnection(connectionID)
	}
	return p
}

type view struct {
	p  *provider
	id string
}

func (p *provider) ForConnection(connectionID string) Reader { return &view{p, connectionID} }

func valueOf(setting Setting) (any, error) { return setting.Value, nil }

func (v *view) GetSettingValue(id string) (any, error)     { return read(v.setting, id, valueOf) }
func (v *view) GetString(id string) (string, error)        { return read(v.setting, id, stringOf) }
func (v *view) GetStringSlice(id string) ([]string, error) { return read(v.setting, id, stringSliceOf) }
func (v *view) GetInt(id string) (int, error)              { return read(v.setting, id, intOf) }
func (v *view) GetIntSlice(id string) ([]int, error)       { return read(v.setting, id, intSliceOf) }
func (v *view) GetFloat(id string) (float64, error)        { return read(v.setting, id, floatOf) }
func (v *view) GetFloatSlice(id string) ([]float64, error) { return read(v.setting, id, floatSliceOf) }
func (v *view) GetBool(id string) (bool, error)            { return read(v.setting, id, boolOf) }

// setting is the plugin-level setting with the connection's value, unless that no longer fits (logged by ID).
func (v *view) setting(id string) (Setting, error) {
	v.p.storeMu.RLock()
	setting, err := v.p.getSettingLocked(id)
	raw, found := v.p.overrides[v.id][id]
	v.p.storeMu.RUnlock()
	if err != nil || !found || !setting.Overridable() {
		return setting, err
	}
	if value, nerr := setting.NormalizeValue(raw); nerr != nil {
		v.p.logger.Warnw("connection override ignored", "setting", id, "error", nerr)
	} else {
		setting.Value = value
	}
	return setting, nil
}

func (p *provider) CommitOverrides(
	ctx context.Context, table Overrides, persist func(Overrides) error,
) (CommitResult, error) {
	if err := p.writeMu.lock(ctx); err != nil {
		return CommitResult{}, err
	}
	defer p.writeMu.Unlock()
	normalized, err := p.normalizeOverrides(table)
	if err != nil {
		return CommitResult{}, &ValidationError{Err: err}
	}
	if err = ctx.Err(); err == nil && persist != nil {
		err = persist(normalized)
	}
	if err != nil {
		return CommitResult{}, err
	}
	p.storeMu.Lock()
	p.overrides = normalized
	p.storeMu.Unlock()
	return CommitResult{Committed: true, Applied: true}, nil
}

// normalizeOverrides validates outside storeMu, so validators may read the provider, and returns a detached copy.
func (p *provider) normalizeOverrides(table Overrides) (Overrides, error) {
	if len(table) > maxOverrideConnections {
		return nil, errors.New("too many connections")
	}
	normalized := make(Overrides, len(table))
	for conn, values := range table {
		if conn == "" || len(conn) > maxConnectionIDBytes || strings.ContainsFunc(conn, unicode.IsControl) {
			return nil, errors.New("invalid connection ID")
		}
		normalized[conn] = make(map[string]any, len(values))
		for id, value := range values {
			setting, err := p.GetSetting(id)
			if err == nil && !setting.Overridable() {
				err = ErrNotOverridable
			}
			if err == nil {
				err = setting.SetValue(value)
			}
			if err != nil {
				return nil, err
			}
			normalized[conn][id] = setting.Value
		}
	}
	return normalized, nil
}
