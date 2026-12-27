package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

func checkCommand() *cobra.Command {
	var opts plugincheck.Options
	var format string
	var verbose bool
	command := &cobra.Command{
		Use:   "check [folder]",
		Short: "Say all that is wrong with a plugin, with file and line",
		Long: "Check the plugin in a folder, the current one by default: its manifest and data files, its versions, the " +
			"build, vet and tests of its Go code, the typecheck, tests and build of its UI, its archive, the app build " +
			"of its installed runtime, or of --app, and what publishing needs. " +
			"Every stage that can run does. A check writes only " +
			"what pnpm install and pnpm run build write.\n\n" +
			"What could not be compared with an app is named, and the verdict is then unverified. With --app, an app " +
			"that nothing is known of is a stage that could not run.\n\n" +
			"Exit status: 0 no error, 1 errors, 2 command usage, 5 a stage could not run.\n\nJSON follows " +
			"https://omniview.dev/schema/contract/check-report/v1.json.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != formatText && format != formatJSON {
				return cliexit.Usage("--format is text or json")
			}
			for _, app := range opts.Apps {
				if err := plugincheck.CheckAppSpec(app); err != nil {
					return cliexit.Usage("--app: " + err.Error())
				}
			}
			if opts.Quick && len(opts.Apps) > 0 {
				return cliexit.Usage("--app compares with what is built: leave out --quick")
			}
			opts.Dir = "."
			if len(args) == 1 {
				opts.Dir = args[0]
			}
			if verbose {
				opts.Output = cmd.ErrOrStderr()
			}
			report, err := plugincheck.Run(cmd.Context(), opts)
			if err != nil {
				return checkFailed(cmd, format, err)
			}
			if format == formatJSON {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				encoder.SetEscapeHTML(false)
				err = encoder.Encode(report)
			} else {
				_, err = io.WriteString(cmd.OutOrStdout(), checkText(report))
			}
			switch {
			case err != nil:
				return cliexit.Exit(cliexit.StatusFailure)
			case report.Errors() > 0:
				return cliexit.Exit(cliexit.StatusInvalid)
			case report.Incomplete():
				return cliexit.Exit(cliexit.StatusFailure)
			}
			return nil
		},
	}
	flags := command.Flags()
	flags.BoolVar(&opts.Quick, "quick", false, "start no program: manifest, versions, data files and publishing data")
	flags.BoolVar(&opts.Publish, "publish", false, "make errors of what would keep the plugin from being published")
	flags.BoolVar(&opts.SourceMaps, "source-maps", false, "pack the source maps of the built UI, which publishes the "+
		"source they hold")
	flags.StringArrayVar(&opts.Owners, "owner", nil,
		"the folder or plugin.yaml of a plugin that this one requires: warn of what it does not export (repeatable)")
	flags.StringArrayVar(&opts.Apps, "app", nil, "an app to compare with: a version of @omniviewdev/runtime, such as "+
		"0.37.0, or a tag, such as nightly (repeatable; needs npm)")
	flags.BoolVar(&verbose, "verbose", false, "write what the programs say to standard error")
	flags.StringVar(&format, "format", formatText, "text or json")
	return command
}

// checkFailed is a check that could not be made at all. With --format json standard output still holds one document.
func checkFailed(cmd *cobra.Command, format string, err error) error {
	if format != formatJSON {
		return cliexit.Fail(cliexit.StatusFailure, "check_failed", err.Error())
	}
	if werr := json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
		"error": map[string]string{"code": "check_failed", "message": err.Error()},
	}); werr != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	return cliexit.Exit(cliexit.StatusFailure)
}

// checkText is the report for a person: a line for each finding, errors first, then what the plugin asks for, its
// sizes, what it was compared with, what did not run, and the verdict.
func checkText(report plugincheck.Report) string {
	var out strings.Builder
	for _, f := range report.Findings {
		writeCheckFinding(&out, f)
	}
	writeAsks(&out, report.Asks)
	writeSizes(&out, report.Sizes)
	for _, target := range report.Targets {
		fmt.Fprintf(&out, "compared with %s (%s): %s", target.App, target.From, target.Fit)
		if len(target.NotCompared) > 0 {
			fmt.Fprintf(&out, "; not compared: %s", strings.Join(target.NotCompared, ", "))
		}
		out.WriteByte('\n')
	}
	skipped := writeUnrun(&out, report.Stages)
	for _, what := range report.NotCompared {
		fmt.Fprintf(&out, "not compared: %s\n", printable(what))
	}
	fmt.Fprintf(&out, "%s · %s, %s", report.Verdict, counted(report.Errors(), "error"),
		counted(report.Warnings(), "warning"))
	if skipped > 0 {
		fmt.Fprintf(&out, ", %s not run", counted(skipped, "stage"))
	}
	out.WriteByte('\n')
	return out.String()
}

// writeUnrun says which stages did not run, and why one that has errors stopped early. It gives how many did not run.
func writeUnrun(out *strings.Builder, stages []plugincheck.Stage) int {
	var skipped, stopped []string
	for _, stage := range stages {
		why := fmt.Sprintf("%s (%s)", stage.Stage, stage.Reason)
		switch {
		case stage.State == plugincheck.StateNotRun && !stage.Absent():
			skipped = append(skipped, why)
		case stage.State == plugincheck.StateFailed && stage.Reason != "":
			stopped = append(stopped, why)
		}
	}
	if len(stopped) > 0 {
		fmt.Fprintf(out, "not finished: %s\n", strings.Join(stopped, ", "))
	}
	if len(skipped) > 0 {
		fmt.Fprintf(out, "not run: %s\n", strings.Join(skipped, ", "))
	}
	return len(skipped)
}

// writeCheckFinding writes `file:line: severity rule: message. Fix: hint`, with further lines of a message below.
func writeCheckFinding(out *strings.Builder, f contract.Finding) {
	at := f.File
	if f.Line > 0 {
		at = fmt.Sprintf("%s:%d", f.File, f.Line)
	}
	if at != "" {
		fmt.Fprintf(out, "%s: ", printable(at))
	}
	message, more, _ := strings.Cut(f.Message, "\n")
	fmt.Fprintf(out, "%s %s: %s", f.Severity, f.Rule, message)
	if f.Hint != "" {
		fmt.Fprintf(out, " Fix: %s", f.Hint)
	}
	out.WriteByte('\n')
	if more != "" {
		fmt.Fprintf(out, "    %s\n", strings.ReplaceAll(more, "\n", "\n    "))
	}
}

func writeSizes(out *strings.Builder, sizes []plugincheck.Size) {
	for i, size := range sizes {
		lead := " · "
		if i == 0 {
			lead = "sizes: "
		}
		fmt.Fprintf(out, "%s%s %s, %s unpacked", lead, size.Name, bytesText(size.Packed), bytesText(size.Unpacked))
	}
	if len(sizes) > 0 {
		out.WriteByte('\n')
	}
}

func writeAsks(out *strings.Builder, asks plugincheck.Asks) {
	if len(asks.Capabilities) == 0 {
		return
	}
	fmt.Fprintf(out, "asks: %s", strings.Join(asks.Capabilities, ", "))
	for _, c := range asks.Connections {
		fmt.Fprintf(out, " · %s %s · %s", c.Plugin, strings.Join(c.Operations, ", "), counted(c.ResourceTypes, "type"))
		if c.Optional {
			out.WriteString(", optional")
		}
	}
	out.WriteByte('\n')
}

func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func bytesText(n int64) string {
	const kilo, mega = 1 << 10, 1 << 20
	switch {
	case n >= mega:
		return fmt.Sprintf("%.1f MB", float64(n)/mega)
	case n >= kilo:
		return fmt.Sprintf("%.1f KB", float64(n)/kilo)
	}
	return fmt.Sprintf("%d B", n)
}
