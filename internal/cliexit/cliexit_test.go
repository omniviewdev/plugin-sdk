package cliexit_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func render(args []string, err error) (int, string, string) {
	var out, diagnostics bytes.Buffer
	status := cliexit.Render(args, &out, &diagnostics, err)
	return status, out.String(), diagnostics.String()
}

func TestRenderWritesOneDiagnosticLine(t *testing.T) {
	err := cliexit.Fail(cliexit.StatusInvalid, "theme_lint", "first\n  second")
	status, out, diagnostics := render([]string{"lint"}, err)
	require.Equal(t, 1, status)
	require.Empty(t, out)
	require.Equal(t, "theme_lint: first second\n", diagnostics)
}

func TestRenderWritesTheErrorObjectUnderJSON(t *testing.T) {
	for _, flag := range []string{"--json", "--json=true", "--json=1"} {
		t.Run(flag, func(t *testing.T) {
			err := cliexit.Fail(cliexit.StatusFailure, "theme_lint_failed", "no compiler")
			status, out, diagnostics := render([]string{"lint", flag}, err)
			require.Equal(t, 5, status)
			require.Empty(t, diagnostics)
			require.JSONEq(t, `{"error":{"code":"theme_lint_failed","message":"no compiler"}}`, out)
			require.Equal(t, 1, strings.Count(out, "\n"), "one line")
		})
	}
}

func TestRenderIgnoresJSONThatIsOffOrAfterTheSeparator(t *testing.T) {
	for _, args := range [][]string{{"--json=false"}, {"--json=maybe"}, {"--", "--json"}, {"lint"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			status, out, diagnostics := render(args, cliexit.Usage("bad"))
			require.Equal(t, 2, status)
			require.Empty(t, out)
			require.Equal(t, "usage: bad\n", diagnostics)
		})
	}
}

func TestRenderCountsTheLastJSONFlag(t *testing.T) {
	status, out, _ := render([]string{"--json", "--json=false", "--json=1"}, cliexit.Usage("bad"))
	require.Equal(t, 2, status)
	require.Contains(t, out, `"code":"usage"`)
}

func TestRenderExitWritesNothing(t *testing.T) {
	status, out, diagnostics := render([]string{"--json"}, cliexit.Exit(cliexit.StatusInvalid))
	require.Equal(t, 1, status)
	require.Empty(t, out)
	require.Empty(t, diagnostics)
}

func TestRenderNilIsSuccess(t *testing.T) {
	status, out, diagnostics := render(nil, nil)
	require.Zero(t, status)
	require.Empty(t, out)
	require.Empty(t, diagnostics)
}

func TestRenderFindsAWrappedError(t *testing.T) {
	status, _, diagnostics := render(nil, fmt.Errorf("outer: %w", cliexit.Fail(cliexit.StatusInvalid, "x", "inner")))
	require.Equal(t, 1, status)
	require.Equal(t, "x: inner\n", diagnostics)
}

func TestRenderHidesTheTextOfAForeignError(t *testing.T) {
	status, _, diagnostics := render(nil, errors.New(`unknown command "secret-token" for "ov"`))
	require.Equal(t, 2, status)
	require.Equal(t, "usage: invalid command or arguments; see command help\n", diagnostics)
}

func TestFlagErrorNamesNoFlag(t *testing.T) {
	err := cliexit.FlagError(&cobra.Command{}, errors.New("unknown flag: --secret"))
	status, _, diagnostics := render(nil, err)
	require.Equal(t, 2, status)
	require.Equal(t, "usage: invalid command flags; see command help\n", diagnostics)
}

func TestRenderReportsAWriteFailureAsAToolFailure(t *testing.T) {
	err := cliexit.Usage("bad")
	require.Equal(t, 5, cliexit.Render([]string{"--json"}, failingWriter{}, &bytes.Buffer{}, err))
	require.Equal(t, 5, cliexit.Render(nil, &bytes.Buffer{}, failingWriter{}, err))
}
