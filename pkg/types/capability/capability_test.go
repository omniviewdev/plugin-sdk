package capability_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// The table is the spec: each row lists its name and its one kind.
type testRow struct {
	name    string
	backend bool
	ui      bool
	data    bool
}

func rows() []testRow {
	return []testRow{
		{name: "resource", backend: true},
		{name: "exec", backend: true},
		{name: "networker", backend: true},
		{name: "log", backend: true},
		{name: "log.v2", backend: true},
		{name: "metric", backend: true},
		{name: "settings", backend: true},
		{name: "credential", backend: true},
		{name: "ui", ui: true},
		{name: "visuals", data: true},
		{name: "themes", data: true},
		{name: "checks", data: true},
		{name: "agent", data: true},
		{name: "signals", backend: true},
	}
}

func TestCapabilitySignalsIsABackendCapability(t *testing.T) {
	parsed, ok := capability.Parse("signals")
	require.True(t, ok)
	require.Equal(t, capability.Signals, parsed)
	require.True(t, parsed.IsBackend(), "a signals provider is served by a plugin process")
	require.False(t, parsed.IsData())
	require.True(t, capability.HasBackend([]string{"signals"}))
	names := capability.Names()
	require.Equal(t, "signals", names[len(names)-1], "the row is the last one")
	require.Len(t, names, 15)
	require.NoError(t, capability.Validate([]string{"signals", "log.v2"}), "it is declared beside the log capabilities")
}

func TestEveryRow(t *testing.T) {
	var want []string
	for _, row := range rows() {
		want = append(want, row.name)
		t.Run(row.name, func(t *testing.T) {
			parsed, ok := capability.Parse(row.name)
			require.True(t, ok)
			require.Equal(t, row.name, parsed.String())
			require.Equal(t, row.backend, parsed.IsBackend())
			require.Equal(t, row.data, parsed.IsData())
			kinds := 0
			for _, is := range []bool{parsed.IsBackend(), parsed == capability.UI, parsed.IsData()} {
				if is {
					kinds++
				}
			}
			require.Equal(t, 1, kinds, "a capability is exactly one of backend, UI and data")
		})
	}
	require.Equal(t, want, capability.Names(), "Names is the table order")
}

func TestNamesIsACopy(t *testing.T) {
	names := capability.Names()
	names[0] = "changed"
	require.NotEqual(t, "changed", capability.Names()[0])
}

func TestParseRefusesWhatIsNotAName(t *testing.T) {
	for _, name := range []string{
		"", "Resource", "UI", "THEMES", "log.V2", " ui", "ui ", "agents", "Agent", "credential-future",
		// The custom tools lane is gone: its capability is no longer a name.
		"tools", "Tools",
	} {
		parsed, ok := capability.Parse(name)
		require.False(t, ok, name)
		require.Empty(t, parsed, name)
		require.False(t, capability.Capability(name).IsBackend(), name)
		require.False(t, capability.Capability(name).IsData(), name)
	}
}

func TestValidate(t *testing.T) {
	require.NoError(t, capability.Validate(nil))
	require.NoError(t, capability.Validate(capability.Names()))

	require.ErrorContains(t, capability.Validate([]string{"resource", "bogus"}), `unknown capability "bogus"`)
	require.ErrorContains(t, capability.Validate([]string{"Resource"}), `unknown capability "Resource"`)
	require.ErrorContains(t, capability.Validate([]string{""}), `unknown capability ""`)
	require.ErrorContains(t, capability.Validate([]string{"ui", "resource", "ui"}), `duplicate capability "ui"`)
}

func TestHasBackend(t *testing.T) {
	require.False(t, capability.HasBackend(nil))
	require.False(t, capability.HasBackend([]string{"ui", "themes", "bogus"}))
	require.True(t, capability.HasBackend([]string{"ui", "log.v2"}))
	for _, row := range rows() {
		require.Equal(t, row.backend, capability.HasBackend([]string{row.name}), row.name)
	}
	require.True(t, slices.Contains(capability.Names(), "credential"))
}
