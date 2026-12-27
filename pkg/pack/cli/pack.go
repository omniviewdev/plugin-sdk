package cli

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

func packCommand() *cobra.Command {
	var opts pack.Options
	command := &cobra.Command{
		Use:   "pack",
		Short: "Make the archives of a plugin, with what it uses",
		Long: "Make one archive per binary, or one for a plugin with no backend, from the manifest, the built UI and " +
			"the binaries. Each holds contract.json, which pack computes. pack compiles nothing: build the binaries as " +
			"<binaries>/<os>_<arch>/plugin[.exe] and the UI with omniviewBundleV1() first. It runs the Go command in " +
			"--dir and the binary of this system in describe mode.",
		Args: exactly(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := emptyHost(cmd); err != nil {
				return err
			}
			if !cmd.Flags().Changed("ui") {
				opts.UI = filepath.Join(opts.Dir, "ui", "dist")
			}
			if !cmd.Flags().Changed("out") {
				opts.Out = filepath.Join(opts.Dir, "dist")
			}
			result, err := pack.Build(cmd.Context(), opts)
			if err != nil {
				return failure(cmd, err)
			}
			for _, finding := range result.Unverified {
				if _, err = fmt.Fprintf(cmd.ErrOrStderr(), "unverified: %s %s\n", finding.Rule, finding.Message); err != nil {
					return failure(cmd, err)
				}
			}
			for _, finding := range result.Warnings {
				if _, err = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s %s\n", finding.Rule, finding.Message); err != nil {
					return failure(cmd, err)
				}
			}
			for _, written := range result.Written {
				if _, err = fmt.Fprintln(cmd.OutOrStdout(), written); err != nil {
					return failure(cmd, err)
				}
			}
			return nil
		},
	}
	flags := command.Flags()
	flags.StringVar(&opts.Dir, "dir", ".", "root of the plugin's source")
	flags.StringVar(&opts.Binaries, "binaries", "", "folder of <os>_<arch>/plugin[.exe]")
	flags.StringVar(&opts.UI, "ui", "", "folder of the built UI (default <dir>/ui/dist)")
	flags.StringVar(&opts.Out, "out", "", "folder for the archives (default <dir>/dist)")
	flags.StringVar(&opts.Version, "version", "", "version to stamp into the packed files")
	flags.StringVar(&opts.ID, "id", "", "plugin id to stamp into the packed files")
	flags.StringVar(&opts.Host, "host", "", hostUsage)
	flags.StringVar(&opts.HostSDK, "host-sdk", "", hostSDKUsage)
	flags.BoolVar(&opts.FactsOnly, "facts-only", false, "write <out>/contract.json and no archive")
	flags.BoolVar(&opts.SourceMaps, "source-maps", false, "pack source maps, which publishes the source they hold")
	return command
}
