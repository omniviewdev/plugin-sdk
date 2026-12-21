// Command ov is the Omniview plugin author's tool. Each command group lives in its own package; newRoot lists them.
package main

import (
	"context"
	"io"
	"os"
	"runtime/debug"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	themecli "github.com/omniviewdev/plugin-sdk/pkg/theme/cli"
)

// version is stamped at release time with -ldflags "-X main.version=<version>". A source build leaves it empty.
var version string

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

// run executes ov with args and returns its exit status. It renders every error once, through cliexit.
func run(ctx context.Context, args []string, out, diagnostics io.Writer) int {
	root := newRoot()
	if args == nil {
		args = []string{}
	}
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(diagnostics)
	return cliexit.Render(args, out, diagnostics, root.ExecuteContext(ctx))
}

func newRoot() *cobra.Command {
	info, ok := debug.ReadBuildInfo()
	root := &cobra.Command{
		Use:           "ov",
		Short:         "Author Omniview plugins",
		Version:       resolveVersion(version, info, ok),
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(cliexit.FlagError)
	root.AddCommand(
		themecli.NewCommand(),
	)
	return root
}

// resolveVersion returns the stamped version, else the module version of a source build.
func resolveVersion(stamped string, info *debug.BuildInfo, ok bool) string {
	if stamped != "" {
		return stamped
	}
	if ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}
