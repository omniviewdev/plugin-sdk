package settings

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/omniviewdev/plugin-sdk/internal/settingswire"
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

// ConnectionOverride returns a detached normalized explicit override and
// its process-local revision. Defaults and plugin-wide values never qualify.
// Revisions are stable across unrelated commits; removing and re-adding an
// entry gets a new revision even when the re-added value is identical.
func ConnectionOverride(p Provider, connectionID, id string) (value any, revision uint64, ok bool) {
	if p, ok := p.(interface {
		ConnectionOverride(string, string) (any, uint64, bool)
	}); ok {
		return p.ConnectionOverride(connectionID, id)
	}
	return nil, 0, false
}

type overrideKey struct{ connection, setting string }

func (p *provider) ConnectionOverride(connectionID, id string) (any, uint64, bool) {
	p.storeMu.RLock()
	value, ok := p.overrides[connectionID][id]
	revision := p.overrideRevisions[overrideKey{connectionID, id}]
	p.storeMu.RUnlock()
	if !ok {
		return nil, 0, false
	}
	// Published tables are immutable. Detach outside the lock.
	return detach(value), revision, true
}

// OverrideValue is a detached explicit value and its process-local revision.
type OverrideValue struct {
	Value    any
	Revision uint64
}

// ConnectionOverrides snapshots only the requested explicit values from a
// single committed table. Absent keys are omitted, not inherited.
func ConnectionOverrides(p Provider, connectionID string, ids ...string) map[string]OverrideValue {
	if p, ok := p.(interface {
		ConnectionOverrides(string, ...string) map[string]OverrideValue
	}); ok {
		return p.ConnectionOverrides(connectionID, ids...)
	}
	return nil
}

func (p *provider) ConnectionOverrides(connectionID string, ids ...string) map[string]OverrideValue {
	var result map[string]OverrideValue
	p.storeMu.RLock()
	values := p.overrides[connectionID]
	for _, id := range ids {
		if value, ok := values[id]; ok {
			if result == nil {
				result = make(map[string]OverrideValue, min(len(ids), len(values)))
			}
			result[id] = OverrideValue{Value: value, Revision: p.overrideRevisions[overrideKey{connectionID, id}]}
		}
	}
	p.storeMu.RUnlock()
	// The table remains immutable; detach values without holding the lock.
	for id, entry := range result {
		entry.Value = detach(entry.Value)
		result[id] = entry
	}
	return result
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
	if settingswire.IsLegacy(ctx) && p.declaresNativeManaged() {
		return CommitResult{}, settingswire.ErrNativeOverrides
	}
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
	for key := range p.overrideRevisions {
		if _, kept := normalized[key.connection][key.setting]; !kept {
			delete(p.overrideRevisions, key)
		}
	}
	for connection, values := range normalized {
		for id, value := range values {
			old, had := p.overrides[connection][id]
			if had && reflect.DeepEqual(old, value) {
				continue
			}
			if p.overrideRevisions == nil {
				p.overrideRevisions = make(map[overrideKey]uint64)
			}
			p.overrideSerial++
			p.overrideRevisions[overrideKey{connection, id}] = p.overrideSerial
		}
	}
	p.overrides = normalized
	p.storeMu.Unlock()
	return CommitResult{Committed: true, Applied: true}, nil
}

// declaresNativeManaged is checked while holding writeMu, so a re-registration
// cannot introduce a native field after the wire adapter checks the schema.
func (p *provider) declaresNativeManaged() bool {
	p.storeMu.RLock()
	defer p.storeMu.RUnlock()
	for _, category := range p.store {
		for _, setting := range category.Settings {
			if setting.NativeManaged {
				return true
			}
		}
	}
	return false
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
