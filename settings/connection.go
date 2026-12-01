package settings

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// A table is bounded, so that a host cannot make the plugin hold or validate more than this.
const (
	MaxOverrideConnections = 1024    // connections in a table
	MaxConnectionIDBytes   = 256     // bytes in a connection ID
	MaxOverridesBytes      = 1 << 20 // bytes of a table on the wire, well under gRPC's 4 MiB message limit
	maxOverrideViolations  = 16      // offenders a refusal names
)

// Overrides is the complete table of per-connection values: connection ID, then setting ID.
type Overrides map[string]map[string]any

// OverridesPersistFunc durably saves the normalized table, as PersistFunc does values. It receives a copy and
// may read the provider, but must not mutate it.
type OverridesPersistFunc func(Overrides) error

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
	// CommitOverrides replaces the whole table with values normalized and validated like plugin-level ones, and
	// publishes it only after persist succeeds. A refused table is a *ValidationError that leaves the current
	// table in force; its Violations name the offenders, at most 16, in sorted order.
	CommitOverrides(ctx context.Context, table Overrides, persist OverridesPersistFunc) (CommitResult, error)
}

// FieldViolation is a field that a refused commit named, and why. The reason is fixed text, never a value.
type FieldViolation struct{ Field, Description string }

// ConnectionField is the field that names a connection of a table in a FieldViolation:
// overrides.connections["<connection>"].
func ConnectionField(connection string) string {
	return fmt.Sprintf("overrides.connections[%q]", connection)
}

// OverrideField is the field that names a setting's entry for a connection in a FieldViolation:
// overrides.connections["<connection>"].values["<setting>"], whatever the setting ID, an empty one included.
func OverrideField(connection, setting string) string {
	return ConnectionField(connection) + fmt.Sprintf(".values[%q]", setting)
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
	ctx context.Context, table Overrides, persist OverridesPersistFunc,
) (CommitResult, error) {
	if err := p.writeMu.lock(ctx); err != nil {
		return CommitResult{}, err
	}
	defer p.writeMu.Unlock()
	normalized, err := p.normalizeOverrides(table)
	if err != nil {
		return CommitResult{}, err
	}
	if err = ctx.Err(); err == nil && persist != nil {
		copied, _ := detach(normalized).(Overrides) // keeps the type: what persist does to it stays with it
		err = persist(copied)
	}
	if err != nil {
		return CommitResult{}, err
	}
	p.storeMu.Lock()
	p.overrides = normalized
	p.storeMu.Unlock()
	return CommitResult{Committed: true, Applied: true}, nil
}

// normalizeOverrides validates outside storeMu, so validators may read the provider, and returns a detached
// table. Entries are checked in sorted order, so a refusal names the same offenders every time.
func (p *provider) normalizeOverrides(table Overrides) (Overrides, error) {
	if len(table) > MaxOverrideConnections {
		err := fmt.Errorf("overrides name %d connections, over the limit of %d", len(table), MaxOverrideConnections)
		return nil, &ValidationError{Err: err}
	}
	normalized, refused := make(Overrides, len(table)), &ValidationError{}
	var names []string // the setting IDs and reasons for the message: never a value or a connection ID
	refuse := func(field, id, reason string) {
		refused.Violations = append(refused.Violations, FieldViolation{field, reason})
		if id != "" {
			reason = fmt.Sprintf("%.64q: %s", id, reason)
		}
		names = append(names, reason)
	}
	for _, conn := range slices.Sorted(maps.Keys(table)) {
		if len(names) == maxOverrideViolations {
			break
		}
		if conn == "" || len(conn) > MaxConnectionIDBytes || strings.ContainsFunc(conn, unicode.IsControl) {
			refuse(ConnectionField(conn), "", "invalid connection ID")
			continue
		}
		normalized[conn] = make(map[string]any, len(table[conn]))
		for _, id := range slices.Sorted(maps.Keys(table[conn])) {
			if len(names) == maxOverrideViolations {
				break
			}
			setting, err := p.GetSetting(id)
			switch {
			case err != nil:
				refuse(OverrideField(conn, id), id, "unknown setting")
			case !setting.Overridable():
				refuse(OverrideField(conn, id), id, "not overridable")
			case setting.SetValue(table[conn][id]) != nil: // which also leaves the normalized value in setting
				refuse(OverrideField(conn, id), id, "invalid value")
			default:
				normalized[conn][id] = setting.Value
			}
		}
	}
	if len(names) > 0 {
		refused.Err = errors.New("overrides refused: " + strings.Join(names, "; "))
		return nil, refused
	}
	return normalized, nil
}
