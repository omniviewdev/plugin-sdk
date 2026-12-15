package severity_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

func TestTheSixSteps(t *testing.T) {
	for _, tc := range []struct {
		step severity.Severity
		text string
		rank int
	}{
		{severity.Trace, "trace", 1},
		{severity.Debug, "debug", 2},
		{severity.Info, "info", 3},
		{severity.Warning, "warning", 4},
		{severity.Error, "error", 5},
		{severity.Fatal, "fatal", 6},
	} {
		t.Run(tc.text, func(t *testing.T) {
			require.Equal(t, tc.text, string(tc.step))
			require.True(t, tc.step.Valid())
			require.Equal(t, tc.rank, tc.step.Rank())
			require.True(t, severity.Severity(tc.text).Valid(), "a step read back from its text is the step")
			require.Equal(t, tc.rank, severity.Severity(tc.text).Rank())
		})
	}
}

func TestAllListsTheSixStepsInRankOrder(t *testing.T) {
	all := severity.All()
	require.Equal(t, []severity.Severity{
		severity.Trace, severity.Debug, severity.Info, severity.Warning, severity.Error, severity.Fatal,
	}, all)
	for i, step := range all {
		require.Equal(t, i+1, step.Rank(), "ranks ascend by one from 1, so a rank is its place in the list")
	}
}

func TestUnknownIsNotAStep(t *testing.T) {
	for _, tc := range []struct {
		name string
		text severity.Severity
	}{
		{"the zero value", ""},
		{"a space", " "},
		{"an unknown word", "critical"},
		{"logs v2's spelling of warning", "warn"},
		{"the resource API's normal", "normal"},
		{"upper case", "ERROR"},
		{"title case", "Info"},
		{"a leading space", " info"},
		{"a trailing space", "info "},
		{"a trailing newline", "fatal\n"},
		{"a trailing NUL", "debug\x00"},
		{"the rank as text", "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.False(t, tc.text.Valid())
			require.Zero(t, tc.text.Rank())
		})
	}
}

// A caller may keep and change what All returns, so the next caller must not see the change.
func TestAllIsFresh(t *testing.T) {
	first := severity.All()
	first[0], first[5] = severity.Fatal, severity.Trace

	again := severity.All()
	require.Equal(t, severity.Trace, again[0])
	require.Equal(t, severity.Fatal, again[5])
}

// The frame's severity column carries Rank as its code and logs v2's LogLevel is the scale it was promoted from,
// so the two must stay one set of numbers. The generated enum is the contract of the logs wire.
func TestRankIsTheLogsV2LogLevel(t *testing.T) {
	for _, tc := range []struct {
		step  severity.Severity
		level logsv2pb.LogLevel
	}{
		{severity.Trace, logsv2pb.LogLevel_LOG_LEVEL_TRACE},
		{severity.Debug, logsv2pb.LogLevel_LOG_LEVEL_DEBUG},
		{severity.Info, logsv2pb.LogLevel_LOG_LEVEL_INFO},
		{severity.Warning, logsv2pb.LogLevel_LOG_LEVEL_WARN},
		{severity.Error, logsv2pb.LogLevel_LOG_LEVEL_ERROR},
		{severity.Fatal, logsv2pb.LogLevel_LOG_LEVEL_FATAL},
	} {
		require.Equal(t, int(tc.level), tc.step.Rank(), string(tc.step))
	}
	require.Zero(t, int(logsv2pb.LogLevel_LOG_LEVEL_UNSPECIFIED), "an unspecified level is the unknown severity")
	require.Len(t, logsv2pb.LogLevel_name, len(severity.All())+1, "logs v2 has the six steps and the unspecified zero")
}

// The scale is a leaf: checks, providers and the frame take it without taking anything else.
func TestImportsNothing(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	require.NoError(t, err, "go list -deps")
	require.Equal(t, []string{"github.com/omniviewdev/plugin-sdk/pkg/severity"}, strings.Fields(string(out)),
		"the package and its dependencies, which are none")
}
