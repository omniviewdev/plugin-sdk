// Package cli implements the theme commands of ov.
package cli

import (
	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

const nodeRequirement = "Compilation requires Node.js on PATH."

// NewCommand returns the complete theme command tree.
// Commands return *cliexit.Error values, which the ov binary renders.
func NewCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "theme",
		Short:         "Author and validate declarative Omniview themes",
		Long:          "Author and validate declarative Omniview themes. " + nodeRequirement + "\n\nExit status: 0 success, 1 invalid input, 2 command usage, 5 tool or I/O failure.",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetFlagErrorFunc(cliexit.FlagError)
	root.AddCommand(newCommand(), lintCommand(), reportCommand(), packCommand())
	addInterchangeCommands(root)
	addPreviewCommand(root)
	return root
}

func pathArg(args []string) string {
	if len(args) == 0 {
		return "."
	}
	return args[0]
}
