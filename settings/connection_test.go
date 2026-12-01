package settings

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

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
	for i := range maxOverrideConnections + 1 {
		tooMany[strconv.Itoa(i+1)] = nil
	}
	for name, tc := range map[string]struct {
		table Overrides
		is    error
	}{
		"unknown setting":      {Overrides{"c1": {"nope": "x"}}, ErrSettingNotFound},
		"not flagged":          {Overrides{"c1": {"plain": "x"}}, ErrNotOverridable},
		"sensitive":            {Overrides{"c1": {"secret": "x"}}, ErrNotOverridable},
		"password":             {Overrides{"c1": {"pass": "x"}}, ErrNotOverridable},
		"requires restart":     {Overrides{"c1": {"restart": "x"}}, ErrNotOverridable},
		"wrong type":           {Overrides{"c1": {"count": "x"}}, nil},
		"validator":            {Overrides{"c1": {"text": "bad"}}, nil},
		"empty connection":     {Overrides{"": {"text": "x"}}, nil},
		"long connection":      {Overrides{strings.Repeat("c", maxConnectionIDBytes+1): {"text": "x"}}, nil},
		"control character":    {Overrides{"c\n1": {"text": "x"}}, nil},
		"too many connections": {tooMany, nil},
	} {
		t.Run(name, func(t *testing.T) {
			persisted := false
			_, commitErr := p.CommitOverrides(t.Context(), tc.table, func(Overrides) error { persisted = true; return nil })
			var invalid *ValidationError
			require.ErrorAs(t, commitErr, &invalid)
			if tc.is != nil {
				require.ErrorIs(t, commitErr, tc.is)
			}
			value, _ := ForConnection(p, "c1").GetString("text")
			assert.Equal(t, "kept", value, "the previous table stays in force")
			assert.False(t, persisted)
		})
	}

	limits := Overrides{strings.Repeat("c", maxConnectionIDBytes): nil}
	for i := range maxOverrideConnections - 1 {
		limits[strconv.Itoa(i+1)] = nil
	}
	_, err = p.CommitOverrides(t.Context(), limits, nil)
	require.NoError(t, err, "the limits themselves are allowed")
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
