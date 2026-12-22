// Package cli implements the agent commands of ov.
package cli

import (
	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

// NewCommand returns the agent command tree.
// Commands return *cliexit.Error values, which the ov binary renders.
func NewCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "agent",
		Short: "Author and check the agent pack of a plugin",
		Long: "Author and check the agent pack of a plugin.\n\n" +
			"Exit status: 0 success, 1 invalid input, 2 command usage, 5 tool or I/O failure.",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetFlagErrorFunc(cliexit.FlagError)
	root.AddCommand(newCommand(hooks{}), lintCommand(), evalCommand(hooks{}))
	return root
}
