package settings

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// newOverridable builds NewProvider's provider with one setting of each kind a getter reads, and
// four that no connection may override although the first three declare the flag.
func newOverridable(t *testing.T, logger *zap.SugaredLogger) *provider {
	t.Helper()
	settings := map[string]Setting{}
	for _, s := range []Setting{
		{
			ID: "text", Type: Text, Default: "base",
			Validator: func(v any) ValidationResult { return ValidationResult{Valid: v != "bad"} },
		},
		{ID: "select", Type: Select, Default: "a"},
		{ID: "tags", Type: MultiSelect, Default: []string{"a"}},
		{ID: "count", Type: Integer, Default: 1},
		{ID: "counts", Type: Integer, Default: []int{1}},
		{ID: "ratio", Type: Float, Default: 0.5},
		{ID: "ratios", Type: Float, Default: []float64{0.5}},
		{ID: "on", Type: Toggle, Default: false},
		{ID: "blob", Default: map[string]any{"k": "v"}},
		{ID: "secret", Type: Text, Default: "x", Sensitive: true},
		{ID: "pass", Type: Password, Default: "x"},
		{ID: "restart", Type: Text, Default: "x", RequiresRestart: true},
		{ID: "plain", Type: Text, Default: "x"},
	} {
		s.ConnectionOverridable = s.ID != "plain"
		settings[s.ID] = s
	}
	p, ok := NewProvider(ProviderOpts{
		Logger: logger, PluginID: "test", PluginSettings: []Category{{ID: "plugin", Settings: settings}},
	}).(*provider)
	require.True(t, ok)
	return p
}

func TestForConnectionPrefersOverrideThenPluginValue(t *testing.T) {
	p := newOverridable(t, nil)
	schema := p.ListSettings()["plugin"].Settings
	assert.True(t, schema["text"].Overridable(), "callable on a value: a map element is not addressable")
	require.NoError(t, p.SetSetting("text", "plugin"))
	tags := []string{"x"}
	table := Overrides{"c1": {"text": "mine", "tags": tags, "blob": map[string]any{"k": "mine"}}}
	_, err := p.CommitOverrides(t.Context(), table, nil)
	require.NoError(t, err)
	text := func(conn string) string {
		value, getErr := ForConnection(p, conn).GetString("text")
		require.NoError(t, getErr)
		return value
	}
	assert.Equal(t, "mine", text("c1"))
	assert.Equal(t, "plugin", text("c2"), "another connection reads the plugin-level value, not the default")
	assert.Equal(t, "plugin", text(""))
	c1 := ForConnection(p, "c1")
	blob, _ := c1.GetSettingValue("blob")
	assert.Equal(t, map[string]any{"k": "mine"}, blob)

	tags[0] = "changed by the caller"
	got, _ := c1.GetStringSlice("tags")
	assert.Equal(t, []string{"x"}, got, "the published table shares nothing with the caller's")
	require.NoError(t, p.SetSetting("text", "plugin 2"))
	assert.Equal(t, "plugin 2", text("c2"))
	assert.Equal(t, "mine", text("c1"), "a plugin-level change leaves an override alone")

	_, err = p.CommitOverrides(t.Context(), Overrides{"c2": {"text": "other"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, "plugin 2", text("c1"), "a new table replaces the old one")
	assert.Equal(t, "other", text("c2"))
}

func TestForConnectionWithoutTableReadsPluginValues(t *testing.T) {
	p := newOverridable(t, nil)
	reads := map[string]func(Reader) (any, error){
		"text":   func(r Reader) (any, error) { return r.GetString("text") },
		"select": func(r Reader) (any, error) { return r.GetString("select") },
		"tags":   func(r Reader) (any, error) { return r.GetStringSlice("tags") },
		"count":  func(r Reader) (any, error) { return r.GetInt("count") },
		"counts": func(r Reader) (any, error) { return r.GetIntSlice("counts") },
		"ratio":  func(r Reader) (any, error) { return r.GetFloat("ratio") },
		"ratios": func(r Reader) (any, error) { return r.GetFloatSlice("ratios") },
		"on":     func(r Reader) (any, error) { return r.GetBool("on") },
		"blob":   func(r Reader) (any, error) { return r.GetSettingValue("blob") },
		"nope":   func(r Reader) (any, error) { return r.GetString("nope") },
	}
	for name, read := range reads {
		want, wantErr := read(p)
		if name == "nope" {
			require.ErrorIs(t, wantErr, ErrSettingNotFound)
		} else {
			require.NoError(t, wantErr, name)
		}
		for _, conn := range []string{"c1", ""} {
			got, err := read(ForConnection(p, conn))
			assert.Equal(t, want, got, name)
			assert.Equal(t, wantErr, err, name)
		}
	}

	plain := struct{ Provider }{p}
	_, err := p.CommitOverrides(t.Context(), Overrides{"c1": {"text": "mine"}}, nil)
	require.NoError(t, err)
	value, err := ForConnection(plain, "c1").GetString("text")
	require.NoError(t, err)
	assert.Equal(t, "base", value, "a provider without overrides reads as itself")
}

func TestCommitOverridesRefusesAndKeepsTable(t *testing.T) {
	p := newOverridable(t, nil)
	_, err := p.CommitOverrides(t.Context(), Overrides{"c1": {"text": "kept"}}, nil)
	require.NoError(t, err)
	tooMany := Overrides{}
	for i := range MaxOverrideConnections + 1 {
		tooMany[strconv.Itoa(i+1)] = nil
	}
	for name, tc := range map[string]struct {
		table  Overrides
		reason string // of the offender the refusal names; empty for a table refused past the limits
	}{
		"unknown setting":  {Overrides{"c1": {"nope": "x"}}, "unknown setting"},
		"not flagged":      {Overrides{"c1": {"plain": "x"}}, "not overridable"},
		"sensitive":        {Overrides{"c1": {"secret": "x"}}, "not overridable"},
		"password":         {Overrides{"c1": {"pass": "x"}}, "not overridable"},
		"requires restart": {Overrides{"c1": {"restart": "x"}}, "not overridable"},
		"wrong type":       {Overrides{"c1": {"count": "x"}}, "invalid value"},
		"validator":        {Overrides{"c1": {"text": "bad"}}, "invalid value"},
		"empty connection": {Overrides{"": {"text": "x"}}, "invalid connection ID"},
		"long connection": {
			Overrides{strings.Repeat("c", MaxConnectionIDBytes+1): {"text": "x"}}, "invalid connection ID",
		},
		"control character":    {Overrides{"c\n1": {"text": "x"}}, "invalid connection ID"},
		"too many connections": {tooMany, ""},
	} {
		t.Run(name, func(t *testing.T) {
			persisted := false
			_, commitErr := p.CommitOverrides(t.Context(), tc.table, func(Overrides) error { persisted = true; return nil })
			var invalid *ValidationError
			require.ErrorAs(t, commitErr, &invalid)
			if tc.reason == "" {
				require.Empty(t, invalid.Violations)
			} else {
				require.Len(t, invalid.Violations, 1)
				require.Equal(t, tc.reason, invalid.Violations[0].Description)
			}
			value, _ := ForConnection(p, "c1").GetString("text")
			assert.Equal(t, "kept", value, "the previous table stays in force")
			assert.False(t, persisted)
		})
	}

	limits := Overrides{strings.Repeat("c", MaxConnectionIDBytes): nil}
	for i := range MaxOverrideConnections - 1 {
		limits[strconv.Itoa(i+1)] = nil
	}
	_, err = p.CommitOverrides(t.Context(), limits, nil)
	require.NoError(t, err, "the limits themselves are allowed")
}

func TestRefusedTableNamesTheFirstOffendersInOrderAndNoValues(t *testing.T) {
	p := newOverridable(t, nil)
	table := Overrides{"c-ok": {"text": "fine"}}
	for i := range 20 {
		table[fmt.Sprintf("c%02d", 19-i)] = map[string]any{"plain": "secret-value"}
	}
	// c14 holds the 16th offender and a 17th, which is not named; the invalid IDs sort after every named one.
	table["c05"]["nope"], table["c14"]["nope"] = "secret-value", "secret-value"
	table["z\n"], table["z\r"] = nil, nil
	_, err := p.CommitOverrides(t.Context(), table, nil)
	var invalid *ValidationError
	require.ErrorAs(t, err, &invalid)
	var got, want []string
	for _, v := range invalid.Violations {
		got = append(got, v.Field)
	}
	for _, entry := range []string{
		"c00/plain", "c01/plain", "c02/plain", "c03/plain", "c04/plain", "c05/nope", "c05/plain", "c06/plain",
		"c07/plain", "c08/plain", "c09/plain", "c10/plain", "c11/plain", "c12/plain", "c13/plain", "c14/nope",
	} {
		conn, setting, _ := strings.Cut(entry, "/")
		want = append(want, OverrideField(conn, setting))
	}
	assert.Equal(t, want, got, "sorted, and at most 16")
	assert.Contains(t, err.Error(), `"nope": unknown setting; "plain": not overridable`)
	for _, hidden := range []string{"secret-value", "c00", "c05"} {
		assert.NotContains(t, err.Error(), hidden, "setting IDs are named, never values or connections")
	}
}

func TestCommitOverridesPersistsNormalizedTableBeforePublishing(t *testing.T) {
	p := newOverridable(t, nil)
	count := func() int {
		value, err := ForConnection(p, "c1").GetInt("count")
		require.NoError(t, err)
		return value
	}
	var persisted Overrides
	var visible int
	_, err := p.CommitOverrides(t.Context(), Overrides{"c1": {"count": float64(7)}}, func(table Overrides) error {
		persisted, visible = table, count()
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, Overrides{"c1": {"count": 7}}, persisted, "persist sees normalized values")
	assert.Equal(t, 1, visible, "nothing is published while persist runs")
	assert.Equal(t, 7, count())

	failure := errors.New("not durable")
	_, err = p.CommitOverrides(t.Context(), Overrides{"c1": {"count": 9}}, func(Overrides) error { return failure })
	require.ErrorIs(t, err, failure)
	assert.Equal(t, 7, count(), "a failed persist publishes nothing")
}

func TestPersistReceivesACopyOfTheTable(t *testing.T) {
	p := newOverridable(t, nil)
	_, err := p.CommitOverrides(t.Context(), Overrides{"c1": {"count": 3, "blob": map[string]any{"k": "v"}}},
		func(table Overrides) error {
			table["c1"]["count"] = 99
			as[map[string]any](t, table["c1"]["blob"])["k"] = "edited"
			delete(table, "c1")
			return nil
		})
	require.NoError(t, err)
	count, _ := ForConnection(p, "c1").GetInt("count")
	blob, _ := ForConnection(p, "c1").GetSettingValue("blob")
	assert.Equal(t, 3, count)
	assert.Equal(t, map[string]any{"k": "v"}, blob, "what persist did to its table did not reach the published one")
}

func TestFieldsAreQuotedPathsIntoTheTable(t *testing.T) {
	assert.Equal(t, `overrides.connections["c1"]`, ConnectionField("c1"))
	assert.Equal(t, `overrides.connections["c1"].values["image"]`, OverrideField("c1", "image"))
	assert.Equal(t, `overrides.connections["c1"].values[""]`, OverrideField("c1", ""), "an empty setting ID is still one")
	assert.Equal(t, `overrides.connections["a].values[\"b"].values["x\"y"]`, OverrideField(`a].values["b`, `x"y`),
		"keys are quoted, so no key can pass for part of the path")
}

func TestRefusedEntryIsNamedAtItsOwnLevel(t *testing.T) {
	p := newOverridable(t, nil)
	_, err := p.CommitOverrides(t.Context(), Overrides{"": {"text": "x"}, "c1": {"": "x"}}, nil)
	var invalid *ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Equal(t, []FieldViolation{
		{ConnectionField(""), "invalid connection ID"},
		{OverrideField("c1", ""), "unknown setting"},
	}, invalid.Violations, "an empty setting ID is named as a setting, never as its connection")
}

func as[T any](t *testing.T, v any) T {
	t.Helper()
	typed, ok := v.(T)
	require.True(t, ok)
	return typed
}

// An untyped setting takes a value of any Go type, so the table must detach every map and slice, however
// nested, and hand out copies too.
func TestOverridesShareNoMapOrSliceWithCallerOrReader(t *testing.T) {
	for name, tc := range map[string]struct {
		value  any
		mutate func(*testing.T, any)
	}{
		"map[string]string": {map[string]string{"k": "mine"}, func(t *testing.T, v any) {
			as[map[string]string](t, v)["k"] = "edited"
		}},
		"nested in any": {map[string]any{"m": map[string]int{"x": 1}}, func(t *testing.T, v any) {
			as[map[string]int](t, as[map[string]any](t, v)["m"])["x"] = 2
		}},
		"slice of maps": {[]map[string]string{{"k": "mine"}}, func(t *testing.T, v any) {
			as[[]map[string]string](t, v)[0]["k"] = "edited"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newOverridable(t, nil)
			want := fmt.Sprint(tc.value)
			_, err := p.CommitOverrides(t.Context(), Overrides{"c1": {"blob": tc.value}}, nil)
			require.NoError(t, err)
			tc.mutate(t, tc.value) // the caller edits what it passed in
			got, err := ForConnection(p, "c1").GetSettingValue("blob")
			require.NoError(t, err)
			assert.Equal(t, want, fmt.Sprint(got), "the table kept the caller's value")
			tc.mutate(t, got) // a reader edits what it was handed
			again, err := ForConnection(p, "c1").GetSettingValue("blob")
			require.NoError(t, err)
			assert.Equal(t, want, fmt.Sprint(again), "the table handed out its stored value")
		})
	}
}

func TestForConnectionIgnoresOverrideThatNoLongerFits(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	p := newOverridable(t, zap.New(core).Sugar())
	const conn, value = "connection-42", "override-value"
	_, err := p.CommitOverrides(t.Context(), Overrides{conn: {"text": value, "count": 7}}, nil)
	require.NoError(t, err)
	// The plugin redeclares both settings after the commit: text changes type, count loses its flag.
	retyped := Setting{ID: "text", Type: Integer, Default: 5, ConnectionOverridable: true}
	require.NoError(t, p.RegisterSetting("plugin", retyped))
	require.NoError(t, p.RegisterSetting("plugin", Setting{ID: "count", Type: Integer, Default: 1}))

	view := ForConnection(p, conn)
	number, err := view.GetInt("text")
	require.NoError(t, err)
	assert.Equal(t, 5, number, "an override of the wrong type falls back to the plugin-level value")
	number, err = view.GetInt("count")
	require.NoError(t, err)
	assert.Equal(t, 1, number, "a setting that stopped being overridable reads the plugin-level value")

	ignored := logs.FilterMessage("connection override ignored").All()
	require.Len(t, ignored, 1)
	assert.Equal(t, "text", ignored[0].ContextMap()["setting"])
	logged := fmt.Sprint(ignored[0].ContextMap())
	assert.NotContains(t, logged, conn, "the log names the setting, not the connection")
	assert.NotContains(t, logged, value, "the log holds no value")
}

func TestForConnectionReadsWhileCommitting(t *testing.T) {
	p := newOverridable(t, nil)
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 200 {
				_, err := ForConnection(p, "c1").GetInt("count")
				assert.NoError(t, err)
			}
		})
	}
	for i := range 200 {
		_, err := p.CommitOverrides(t.Context(), Overrides{"c1": {"count": i}}, nil)
		require.NoError(t, err)
	}
	readers.Wait()
}

func TestCommitOverridesHonorsCancellationBeforePersist(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancelling := Setting{ID: "x", Type: Text, ConnectionOverridable: true, Validator: func(any) ValidationResult {
		cancel()
		return ValidationResult{Valid: true}
	}}
	p := newTestProvider(t, Category{ID: "plugin", Settings: map[string]Setting{"x": cancelling}})
	_, err := p.CommitOverrides(ctx, Overrides{"c": {"plugin.x": "v"}}, func(Overrides) error {
		t.Error("persisted after cancellation")
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
}

// Table commits and plugin-level commits share one write lock: their persist callbacks never overlap.
func TestCommitsOfBothKindsAreSerialized(t *testing.T) {
	p := newOverridable(t, nil)
	var running, peak atomic.Int32
	overlap := func() {
		n := running.Add(1)
		for m := peak.Load(); n > m; m = peak.Load() {
			if peak.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(200 * time.Microsecond)
		running.Add(-1)
	}
	var writers sync.WaitGroup
	for w := range 4 {
		writers.Go(func() {
			for i := range 40 {
				var err error
				if w%2 == 0 {
					_, err = p.CommitOverrides(t.Context(), Overrides{fmt.Sprint("c", w): {"count": i}},
						func(Overrides) error { overlap(); return nil })
				} else {
					_, err = p.CommitSettings(t.Context(), map[string]any{"text": strconv.Itoa(i)},
						func(map[string]any) error { overlap(); return nil })
				}
				assert.NoError(t, err)
			}
		})
	}
	writers.Wait()
	assert.EqualValues(t, 1, peak.Load())
}

func TestPanickingPersistKeepsTableAndReleasesTheWriteLock(t *testing.T) {
	p := newOverridable(t, nil)
	_, err := p.CommitOverrides(t.Context(), Overrides{"c1": {"text": "kept"}}, nil)
	require.NoError(t, err)
	require.PanicsWithValue(t, "boom", func() {
		_, _ = p.CommitOverrides(t.Context(), Overrides{"c1": {"text": "new"}}, func(Overrides) error { panic("boom") })
	})
	require.PanicsWithValue(t, "boom", func() {
		_, _ = p.CommitSettings(t.Context(), map[string]any{"text": "plugin"}, func(map[string]any) error { panic("boom") })
	})
	value, _ := ForConnection(p, "c1").GetString("text")
	assert.Equal(t, "kept", value)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err = p.CommitOverrides(ctx, Overrides{"c1": {"text": "after"}}, nil)
	require.NoError(t, err)
	_, err = p.CommitSettings(ctx, map[string]any{"text": "plugin"}, nil)
	require.NoError(t, err)
}

func TestConnectionOverridesFenceExactlyTheApprovedEntries(t *testing.T) {
	p := newOverridable(t, nil)
	require.NoError(t, p.SetSetting("text", "global"))
	require.Empty(t, ConnectionOverrides(p, "owner", "text"), "global settings cannot mint an override")
	config := Overrides{"owner": {"text": "local", "tags": []string{"one"}}}
	_, err := p.CommitOverrides(t.Context(), config, nil)
	require.NoError(t, err)
	got := ConnectionOverrides(p, "owner", "text", "tags", "count")
	require.Len(t, got, 2)
	require.Equal(t, "local", got["text"].Value)
	revision := got["text"].Revision
	require.NotZero(t, revision)
	got["tags"].Value.([]string)[0] = "mutated"
	require.Equal(t, []string{"one"}, ConnectionOverrides(p, "owner", "tags")["tags"].Value)

	config["other"] = map[string]any{"text": "not owner"}
	_, err = p.CommitOverrides(t.Context(), config, nil)
	require.NoError(t, err)
	require.Equal(t, revision, ConnectionOverrides(p, "owner", "text")["text"].Revision)
	_, err = p.CommitOverrides(t.Context(), Overrides{}, nil)
	require.NoError(t, err)
	require.Empty(t, ConnectionOverrides(p, "owner", "text"))
	_, err = p.CommitOverrides(t.Context(), config, nil)
	require.NoError(t, err)
	value, next, ok := ConnectionOverride(p, "owner", "text")
	require.True(t, ok)
	require.Equal(t, "local", value)
	require.Greater(t, next, revision, "clear and identical regrant must retire the old receipt")
}
