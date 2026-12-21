// Command ov is the Omniview plugin author's tool. Each command group lives in its own package; newRoot lists them.
package main

import (
	"context"
	"io"
	"os"
	"runtime/debug"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	agentcli "github.com/omniviewdev/plugin-sdk/pkg/agent/cli"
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
	// Cobra reports a failed --version write as a usage error and drops a failed help write. Both streams are
	// tracked so that any failed write exits with the tool-failure status, as the exit contract says.
	stdout, stderr := &trackedWriter{w: out}, &trackedWriter{w: diagnostics}
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	status := cliexit.Render(args, stdout, stderr, root.ExecuteContext(ctx))
	if status != cliexit.StatusFailure && (stdout.err != nil || stderr.err != nil) {
		return cliexit.StatusFailure
	}
	return status
}

// trackedWriter remembers the first error of its writer.
type trackedWriter struct {
	w   io.Writer
	err error
}

func (t *trackedWriter) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if err != nil && t.err == nil {
		t.err = err
	}
	return n, err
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
		agentcli.NewCommand(),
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
