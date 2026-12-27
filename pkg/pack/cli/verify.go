package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

const (
	formatText = "text"
	formatJSON = "json"
)

func verifyCommand() *cobra.Command {
	var opts pack.VerifyOptions
	var format string
	command := &cobra.Command{
		Use:   "verify <archive>",
		Short: "Check a plugin archive, and with a host, whether the host offers what the plugin uses",
		Long: "Check a plugin archive: its manifest, its data files and its contract.json, and with --host and " +
			"--host-sdk, what the plugin uses against what that host offers. Nothing is extracted or executed. " +
			"The exit status is 1 when the verdict is fail.\n\nJSON follows " +
			"https://omniview.dev/schema/contract/verify-report/v1.json.",
		Args: exactly(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != formatText && format != formatJSON {
				return cliexit.Usage("--format is text or json")
			}
			opts.Archive = args[0]
			report, err := pack.Verify(cmd.Context(), opts)
			if err != nil {
				return failure(cmd, err)
			}
			if format == formatJSON {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				err = encoder.Encode(report)
			} else {
				err = writeReport(cmd.OutOrStdout(), report)
			}
			switch {
			case err != nil:
				return cliexit.Exit(cliexit.StatusFailure)
			case report.Refused():
				return cliexit.Exit(cliexit.StatusInvalid)
			}
			return nil
		},
	}
	flags := command.Flags()
	flags.StringVar(&opts.Host, "host", "", "contract index folder of a host to check against")
	flags.StringVar(&opts.HostSDK, "host-sdk", "", "folder of the plugin-sdk module that the host pins")
	flags.StringVar(&format, "format", formatText, "text or json")
	return command
}

// writeReport writes which way the plugin does not fit, if it does not, then one line for each finding and then the
// verdict.
func writeReport(w io.Writer, report contract.VerifyReport) error {
	if words := report.Fit.Words(); words != "" {
		if _, err := fmt.Fprintln(w, cliexit.SingleLine(words+": "+report.Reason)); err != nil {
			return err
		}
	}
	for _, finding := range report.Findings {
		parts := slices.DeleteFunc([]string{
			finding.Rule, string(finding.Severity), finding.File, finding.Surface, finding.Item, finding.Message,
			finding.Hint,
		}, func(part string) bool { return part == "" })
		if _, err := fmt.Fprintln(w, cliexit.SingleLine(strings.Join(parts, " "))); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "%s %s against %s %s\nverdict: %s\n", report.Subject.ID, report.Subject.Version,
		report.Target.Owner, report.Target.Version, report.Verdict)
	return err
}
