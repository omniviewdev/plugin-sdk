package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/agent"
)

// lintReport is the --json output of ov agent lint.
type lintReport struct {
	Findings []agent.Finding `json:"findings"`
}

func lintCommand() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "lint [path]",
		Short: "Check the agent pack of a plugin folder",
		Long: "Load the agent pack that plugin.yaml declares in the plugin folder, which defaults to the current " +
			"directory, and print what the loader finds, one line per finding: file:line: rule: message. Line 0 " +
			"is a rule about the whole file. A warning line has \"warning:\" before its message. Findings are " +
			"sorted by file, then line. Warnings alone do not fail the command. A pack that passes the lint is " +
			"well formed; that does not make its text safe, and a host still quotes every byte of it as data.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			findings, err := lintDir(dir)
			if err != nil {
				return err
			}
			if err = writeLint(cmd.OutOrStdout(), findings, jsonOutput); err != nil {
				return cliexit.Exit(cliexit.StatusFailure)
			}
			if agent.HasErrors(findings) {
				return cliexit.Exit(cliexit.StatusInvalid)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit a JSON report")
	return cmd
}

// lintDir loads the pack of the plugin in dir and returns the loader's findings.
func lintDir(dir string) ([]agent.Finding, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeLintFailed, "the plugin folder cannot be opened")
	}
	data, _, err := readManifest(root, codeLintFailed)
	root.Close()
	if err != nil {
		return nil, err
	}
	meta, err := decodeManifest(data)
	if err != nil {
		return nil, err
	}
	if meta.Agent == nil {
		return nil, errNoAgent()
	}
	_, findings := agent.LoadDir(dir, *meta.Agent, meta.ID)
	return findings, nil
}

// errNoAgent is the error of a plugin.yaml that declares no agent pack.
func errNoAgent() error {
	return cliexit.Fail(cliexit.StatusInvalid, "no_agent",
		"plugin.yaml declares no agent pack; run ov agent new --dir to add one")
}

// writeLint prints the findings. A file name in a finding is already escaped by the loader, and a message is a
// fixed sentence of the loader, so no byte of the pack reaches the output unescaped.
func writeLint(out io.Writer, findings []agent.Finding, jsonOutput bool) error {
	if jsonOutput {
		report := lintReport{Findings: findings}
		if report.Findings == nil {
			report.Findings = []agent.Finding{}
		}
		return json.NewEncoder(out).Encode(report)
	}
	if err := writeFindings(out, findings); err != nil {
		return err
	}
	if !agent.HasErrors(findings) {
		_, err := fmt.Fprintln(out, "Agent lint passed.")
		return err
	}
	return nil
}

// writeFindings prints one line for each finding: file:line: rule: message.
func writeFindings(out io.Writer, findings []agent.Finding) error {
	for _, f := range findings {
		warning := ""
		if f.Severity == agent.SeverityWarning {
			warning = "warning: "
		}
		if _, err := fmt.Fprintf(out, "%s:%d: %s: %s%s\n", f.File, f.Line, f.Rule, warning, f.Message); err != nil {
			return err
		}
	}
	return nil
}
