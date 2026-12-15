package unit_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/metric"
)

// registry is the list the registry must equal: none and the eight finite base units, each with the family a
// formatter scales it within and, for the two rates, the unit of time.
func registry() []unit.Entry {
	return []unit.Entry{
		{ID: "none", Dimension: "none"},
		{ID: "cores", Dimension: "cores"},
		{ID: "bytes", Dimension: "bytes"},
		{ID: "seconds", Dimension: "seconds"},
		{ID: "count", Dimension: "count"},
		{ID: "ratio", Dimension: "ratio"},
		{ID: "percent", Dimension: "ratio"},
		{ID: "bytes_per_second", Dimension: "bytes", Per: "seconds"},
		{ID: "count_per_second", Dimension: "count", Per: "seconds"},
	}
}

func TestAllIsTheRegistryInOrder(t *testing.T) {
	require.Equal(t, registry(), unit.All())
}

func TestTheConstantsAreTheRegistry(t *testing.T) {
	require.Equal(t, []unit.ID{
		unit.None, unit.Cores, unit.Bytes, unit.Seconds, unit.Count, unit.Ratio, unit.Percent,
		unit.BytesPerSecond, unit.CountPerSecond,
	}, idsOf(unit.All()))
	require.Equal(t, []unit.Dimension{
		unit.DimensionNone, unit.DimensionCount, unit.DimensionBytes, unit.DimensionSeconds, unit.DimensionCores,
		unit.DimensionRatio,
	}, unit.Dimensions())
}

func idsOf(entries []unit.Entry) []unit.ID {
	ids := make([]unit.ID, len(entries))
	for i, entry := range entries {
		ids[i] = entry.ID
	}
	return ids
}

func TestEveryIDIsValid(t *testing.T) {
	for _, want := range registry() {
		t.Run(string(want.ID), func(t *testing.T) {
			require.True(t, unit.Valid(want.ID))
			got, ok := unit.Lookup(want.ID)
			require.True(t, ok)
			require.Equal(t, want, got)
		})
	}
}

func TestOtherTextIsNotAUnit(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   unit.ID
	}{
		{"the empty text", ""},
		{"none in capitals", "None"},
		{"none in upper case", "NONE"},
		{"none with a space", "none "},
		{"none with a leading space", " none"},
		{"a unit in title case", "Bytes"},
		{"a singular", "byte"},
		{"a unit with a trailing newline", "seconds\n"},
		{"a rate spelled with a slash", "bytes/s"},
		{"a rate spelled with a dash", "bytes-per-second"},
		{"a scaled unit", "mebibytes"},
		{"a milli unit", "millicores"},
		{"a unit of another scale", "ms"},
		{"a percent sign", "%"},
		{"a wire code", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.False(t, unit.Valid(tc.id))
			entry, ok := unit.Lookup(tc.id)
			require.False(t, ok)
			require.Equal(t, unit.Entry{}, entry, "a failed lookup returns the zero entry")
		})
	}
}

func TestPerNamesAUnitOfTheRegistry(t *testing.T) {
	rates := 0
	for _, entry := range unit.All() {
		if entry.Per == "" {
			continue
		}
		rates++
		require.True(t, unit.Valid(entry.Per), "%s is per a unit that is not in the registry", entry.ID)
		per, _ := unit.Lookup(entry.Per)
		require.Equal(t, unit.DimensionSeconds, per.Dimension, "%s is per a unit that is not a length of time", entry.ID)
		require.Empty(t, per.Per, "%s is per a rate", entry.ID)
	}
	require.Equal(t, 2, rates, "bytes_per_second and count_per_second are the rates")
}

func TestEveryDimensionIsListedAndUsed(t *testing.T) {
	listed := make(map[unit.Dimension]bool)
	for _, dimension := range unit.Dimensions() {
		require.False(t, listed[dimension], "%s is listed twice", dimension)
		listed[dimension] = true
	}
	used := make(map[unit.Dimension]bool)
	for _, entry := range unit.All() {
		require.True(t, listed[entry.Dimension], "%s is in a dimension that is not listed", entry.ID)
		used[entry.Dimension] = true
	}
	for dimension := range listed {
		require.True(t, used[dimension], "no unit is in the %s dimension", dimension)
	}
}

// A rate is in the dimension of what it counts, so that a formatter scales 1,536 bytes per second as KiB per second.
func TestARateIsInTheDimensionOfWhatItCounts(t *testing.T) {
	rate, _ := unit.Lookup(unit.BytesPerSecond)
	require.Equal(t, unit.DimensionBytes, rate.Dimension)
	rate, _ = unit.Lookup(unit.CountPerSecond)
	require.Equal(t, unit.DimensionCount, rate.Dimension)
	percent, _ := unit.Lookup(unit.Percent)
	ratio, _ := unit.Lookup(unit.Ratio)
	require.Equal(t, ratio.Dimension, percent.Dimension, "ratio and percent are two units of one dimension")
}

// A caller may keep and change what All and Dimensions return, so the next caller must not see the change.
func TestAllAndDimensionsAreFresh(t *testing.T) {
	entries := unit.All()
	entries[0], entries[len(entries)-1] = entries[len(entries)-1], unit.Entry{}
	require.Equal(t, registry(), unit.All())

	dimensions := unit.Dimensions()
	dimensions[0] = ""
	require.Equal(t, unit.DimensionNone, unit.Dimensions()[0])
}

// The units are asked about every time a frame is checked, and what is asked is a lookup, not a copy of the registry.
func TestLookupAllocatesNothing(t *testing.T) {
	var ok bool
	require.Zero(t, testing.AllocsPerRun(100, func() {
		_, ok = unit.Lookup(unit.CountPerSecond)
		ok = ok && unit.Valid(unit.Bytes) && !unit.Valid("bytes ")
	}))
	require.True(t, ok)
}

// The finite metric units stay for the old UI and the plugins' main branches until they are deleted, and the two
// vocabularies must name the same eight units until then. This is the only place a signals package imports them.
func TestTheRegistryAgreesWithTheFiniteMetricUnits(t *testing.T) {
	finite := []string{
		"cores", "bytes", "seconds", "count", "ratio", "percent", "bytes_per_second", "count_per_second",
	}
	for _, text := range finite {
		require.True(t, metric.ValidFiniteUnit(text), "the finite metric units accept %s", text)
		require.True(t, unit.Valid(unit.ID(text)), "the registry accepts %s", text)
	}
	for _, entry := range unit.All() {
		require.Equal(t, entry.ID != unit.None, metric.ValidFiniteUnit(string(entry.ID)),
			"%s is a finite metric unit exactly when it is not none", entry.ID)
	}
	require.Len(t, unit.All(), len(finite)+1, "the registry is the finite units and none")
	for _, text := range []string{"", "None", "byte", "bytes ", "BYTES", "millicores", "ms", "%"} {
		require.False(t, metric.ValidFiniteUnit(text), "the finite metric units refuse %q", text)
		require.False(t, unit.Valid(unit.ID(text)), "the registry refuses %q", text)
	}
}

// The registry is a leaf: the Go fact columns, checks and providers take unit ids without taking a frame.
func TestImportsNothing(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	require.NoError(t, err, "go list -deps")
	require.Equal(t, []string{"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"}, strings.Fields(string(out)),
		"the package and its dependencies, which are none")
}
