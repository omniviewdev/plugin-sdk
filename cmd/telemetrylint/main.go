// Command telemetrylint runs the Omniview telemetry, privacy and hot-path analyzers.
//
//	telemetrylint [-telemetryattrs.registry=telemetry/registry.yaml] [-json] ./...
//	go vet -vettool=$(which telemetrylint) ./...
//
// With -baseline or -write-baseline it runs in baseline mode instead, for CI:
//
//	telemetrylint -write-baseline pkg/telemetry/lint/baseline/plugin-sdk.baseline ./...
//	telemetrylint -baseline pkg/telemetry/lint/baseline/plugin-sdk.baseline ./...
//
// -write-baseline records every current finding; -baseline prints only findings that are not in
// the baseline and exits 1 if there are any (2 on load or usage errors). Findings are keyed by
// category, file and message, not by line, so unrelated edits do not churn the baseline. See
// pkg/telemetry/lint/README.md.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/multichecker"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/baseline"
)

const (
	exitNewFindings = 1
	exitError       = 2

	baselinePerm = 0o600 // only the executable bit matters to git
)

func main() {
	analyzers := lint.Analyzers()
	if !baselineMode(os.Args[1:]) {
		multichecker.Main(analyzers...)
		return
	}
	os.Exit(runBaseline(os.Args[1:], analyzers, os.Stdout, os.Stderr))
}

// baselineMode reports whether args select baseline mode (-baseline or -write-baseline, before
// the first non-flag argument).
func baselineMode(args []string) bool {
	for _, a := range args {
		if a == "--" || !strings.HasPrefix(a, "-") {
			return false
		}
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if name == "baseline" || name == "write-baseline" {
			return true
		}
	}
	return false
}

type options struct {
	check, write, root, tags string
}

func parseFlags(args []string, analyzers []*analysis.Analyzer, stderr io.Writer) (options, []string, error) {
	var o options
	fs := flag.NewFlagSet("telemetrylint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.check, "baseline", "", "fail only on findings not in this baseline file")
	fs.StringVar(&o.write, "write-baseline", "", "write every current finding to this baseline file")
	fs.StringVar(&o.root, "root", ".", "directory finding paths are relative to")
	fs.StringVar(&o.tags, "tags", "", "comma-separated build tags")
	for _, a := range analyzers {
		a.Flags.VisitAll(func(f *flag.Flag) {
			fs.Var(f.Value, a.Name+"."+f.Name, f.Usage)
		})
	}
	if err := fs.Parse(args); err != nil {
		return o, nil, fmt.Errorf("parse flags: %w", err)
	}
	if (o.check == "") == (o.write == "") {
		return o, nil, errors.New("give exactly one of -baseline and -write-baseline")
	}
	patterns := fs.Args()
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	return o, patterns, nil
}

func runBaseline(args []string, analyzers []*analysis.Analyzer, stdout, stderr io.Writer) int {
	o, patterns, err := parseFlags(args, analyzers, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "telemetrylint:", err)
		return exitError
	}
	cfg := baseline.Config{Root: o.root}
	if o.tags != "" {
		cfg.BuildFlags = []string{"-tags=" + o.tags}
	}
	findings, err := baseline.Run(analyzers, cfg, patterns...)
	if err != nil {
		fmt.Fprintln(stderr, "telemetrylint:", err)
		return exitError
	}
	if o.write != "" {
		if werr := writeFile(o.write, findings); werr != nil {
			fmt.Fprintln(stderr, "telemetrylint:", werr)
			return exitError
		}
		fmt.Fprintf(stderr, "telemetrylint: wrote %d findings to %s (%s)\n",
			len(findings), o.write, summary(findings))
		return 0
	}
	return check(o.check, findings, stdout, stderr)
}

func check(path string, findings []baseline.Finding, stdout, stderr io.Writer) int {
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintln(stderr, "telemetrylint:", err)
		return exitError
	}
	defer func() { _ = f.Close() }()
	b, err := baseline.Read(f)
	if err != nil {
		fmt.Fprintf(stderr, "telemetrylint: %s: %v\n", path, err)
		return exitError
	}
	res := baseline.Compare(b, findings)
	for _, n := range res.New {
		fmt.Fprintln(stdout, n.String())
	}
	fmt.Fprintf(stderr, "telemetrylint: %d findings, %d new, %d baselined findings fixed\n",
		len(findings), len(res.New), res.Fixed)
	if res.Fixed > 0 {
		fmt.Fprintf(stderr, "telemetrylint: shrink the baseline: telemetrylint -write-baseline %s ...\n", path)
	}
	if len(res.New) > 0 {
		fmt.Fprintf(stderr, "telemetrylint: new findings by category: %s\n", summary(res.New))
		return exitNewFindings
	}
	return 0
}

func writeFile(path string, findings []baseline.Finding) error {
	var buf bytes.Buffer
	if err := baseline.Write(&buf, findings); err != nil {
		return err
	}
	if err := os.WriteFile(path, buf.Bytes(), baselinePerm); err != nil {
		return fmt.Errorf("write baseline: %w", err)
	}
	return nil
}

func summary(findings []baseline.Finding) string {
	counts := baseline.CountByCategory(findings)
	cats := make([]string, 0, len(counts))
	for c := range counts {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	parts := make([]string, 0, len(cats))
	for _, c := range cats {
		parts = append(parts, fmt.Sprintf("%s %d", c, counts[c]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
