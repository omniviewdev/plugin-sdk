// Package cli implements the plugin commands of ov.
package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// NewCommand returns the plugin command tree. Commands return *cliexit.Error values, which the ov binary renders.
func NewCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "plugin",
		Short: "Create a plugin, check it, pack it, verify its archive and describe its binary",
		Long: "Create a plugin, check it, pack it, verify its archive and describe its binary.\n\n" +
			"Exit status: 0 success, 1 invalid input, 2 command usage, 5 tool or I/O failure.",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetFlagErrorFunc(cliexit.FlagError)
	root.AddCommand(newCommand(newHooks{}), checkCommand(), packCommand(), verifyCommand(), describeCommand())
	return root
}

// exactly refuses any other number of arguments as a usage error, without printing them.
func exactly(n int) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != n {
			return cliexit.Usage(fmt.Sprintf("this command takes %d arguments; see command help", n))
		}
		return nil
	}
}

// failure is how a command fails: a source that a validator refused lists its findings and is invalid input, a file or
// a program that cannot be used is a tool failure, and anything else is invalid input.
// The usage of the flags that name a host, which pack and verify share.
const (
	hostUsage = "a host to check against: a @omniviewdev/runtime package or its dist/contract, or with --host-sdk " +
		"the contract index folder of a host"
	hostSDKUsage = "folder of the plugin-sdk module that the host pins, where --host does not hold it"
)

// emptyHost refuses a --host or --host-sdk that is given with no value: the plugin would be taken for checked against a
// host, and would not be.
func emptyHost(cmd *cobra.Command) error {
	for _, name := range [...]string{"host", "host-sdk"} {
		if flag := cmd.Flags().Lookup(name); flag.Changed && flag.Value.String() == "" {
			return cliexit.Usage("--" + name + " is empty")
		}
	}
	return nil
}

func failure(cmd *cobra.Command, err error) error {
	if errors.Is(err, pack.ErrHostPair) {
		return cliexit.Usage(err.Error())
	}
	if errors.Is(err, pack.ErrHostUnknown) {
		return cliexit.Fail(cliexit.StatusFailure, "app", err.Error())
	}
	var refused *pack.InvalidError
	if errors.As(err, &refused) {
		var lines strings.Builder
		for _, finding := range refused.Findings {
			fmt.Fprintf(&lines, "%s %s %s\n", finding.Rule, finding.File, finding.Message)
		}
		if _, werr := fmt.Fprint(cmd.ErrOrStderr(), lines.String()); werr != nil {
			return cliexit.Fail(cliexit.StatusFailure, "io", werr.Error())
		}
		return cliexit.Exit(cliexit.StatusInvalid)
	}
	var file *fs.PathError
	var program *exec.Error
	var exited *exec.ExitError
	if errors.As(err, &file) || errors.As(err, &program) || errors.As(err, &exited) {
		return cliexit.Fail(cliexit.StatusFailure, "io", err.Error())
	}
	return cliexit.Fail(cliexit.StatusInvalid, "invalid", err.Error())
}
