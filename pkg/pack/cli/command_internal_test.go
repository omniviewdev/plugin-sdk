package cli

import (
	"fmt"
	"os/exec"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

// A program that ran and failed, such as go list or the described binary, is a tool failure and not invalid input.
func TestAProgramThatExitsUnsuccessfullyIsAToolFailure(t *testing.T) {
	exit := exec.Command("sh", "-c", "exit 7").Run()
	var refused *exec.ExitError
	require.ErrorAs(t, exit, &refused)
	var failed *cliexit.Error
	require.ErrorAs(t, failure(&cobra.Command{}, fmt.Errorf("pack: go list: %w", exit)), &failed)
	require.Equal(t, cliexit.StatusFailure, failed.Status)
}
