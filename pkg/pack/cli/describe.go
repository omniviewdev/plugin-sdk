package cli

import (
	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

func describeCommand() *cobra.Command {
	var dir string
	command := &cobra.Command{
		Use:   "describe <binary>",
		Short: "Print what a plugin binary registered",
		Long: "Run a plugin binary that you built in describe mode and print the document it writes. The SDK module of " +
			"the source in --dir must be the one the binary links, and one that can describe.",
		Args: exactly(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := pack.Describe(cmd.Context(), pack.Options{Dir: dir}, args[0])
			if err != nil {
				return failure(cmd, err)
			}
			if _, err = cmd.OutOrStdout().Write(out); err != nil {
				return failure(cmd, err)
			}
			return nil
		},
	}
	command.Flags().StringVar(&dir, "dir", ".", "root of the plugin's source")
	return command
}
