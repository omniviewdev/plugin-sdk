// Command telemetry-codegen validates telemetry/registry.yaml and generates
// the artefacts derived from it (Go and TypeScript constants, the Alloy relay
// allow-list, the frontend span JSON Schema and the markdown catalogue).
//
//	telemetry-codegen -registry telemetry/registry.yaml -out telemetry/gen
//	telemetry-codegen -registry telemetry/registry.yaml -out telemetry/gen -check   # CI: fail on drift
//	telemetry-codegen -registry telemetry/registry.yaml -catalog                    # print the catalogue
//	telemetry-codegen -registry telemetry/registry.yaml -expired -now 2027-06-01    # list expired entries
//
// Exit codes: 0 ok, 1 validation error, expired entries (-fail-expired),
// warnings (-strict) or drift (-check); 2 usage or I/O error.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/codegen"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

// Exit codes.
const (
	exitOK      = 0
	exitFailed  = 1 // validation error, -strict warning, -fail-expired or -check drift
	exitUsage   = 2 // usage or I/O error
	genFileMode = 0o644
	genDirMode  = 0o755
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// config holds the parsed command line.
type config struct {
	regPath, outDir, goPkg, alloyNext    string
	check, catalog, expired, failExpired bool
	strict                               bool
	now                                  time.Time
}

func parseFlags(args []string, stderr io.Writer) (config, bool) {
	var c config
	fs := flag.NewFlagSet("telemetry-codegen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.regPath, "registry", "registry.yaml", "path to registry.yaml")
	fs.StringVar(&c.outDir, "out", "", "output directory (required unless -catalog or -expired)")
	fs.StringVar(&c.goPkg, "go-package", "telemetrykeys", "package name of the Go output")
	fs.StringVar(&c.alloyNext, "alloy-next", "otelcol.processor.batch.default.input",
		"downstream input for the Alloy redaction block")
	fs.BoolVar(&c.check, "check", false, "compare with files in -out instead of writing; exit 1 on drift")
	fs.BoolVar(&c.catalog, "catalog", false, "print the markdown catalogue to stdout and exit")
	fs.BoolVar(&c.expired, "expired", false, "print expired registry entries and exit")
	fs.BoolVar(&c.failExpired, "fail-expired", false, "exit 1 when any entry has expired")
	fs.BoolVar(&c.strict, "strict", false, "treat validation warnings as errors")
	nowFlag := fs.String("now", "", "date used for expiry checks (YYYY-MM-DD, default today)")
	if err := fs.Parse(args); err != nil {
		return c, false
	}
	c.now = time.Now()
	if *nowFlag != "" {
		t, err := time.Parse(time.DateOnly, *nowFlag)
		if err != nil {
			fmt.Fprintln(stderr, "bad -now:", err)
			return c, false
		}
		c.now = t
	}
	return c, true
}

func run(args []string, stdout, stderr io.Writer) int {
	c, ok := parseFlags(args, stderr)
	if !ok {
		return exitUsage
	}
	raw, err := os.ReadFile(c.regPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitUsage
	}
	reg, err := registry.Decode(bytes.NewReader(raw))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailed
	}
	issues := reg.Validate()
	for _, is := range issues {
		fmt.Fprintln(stderr, is)
	}
	if issues.HasErrors() || (c.strict && len(issues) > 0) {
		return exitFailed
	}

	if code, done := reportExpired(c, reg.Expired(c.now), stdout, stderr); done {
		return code
	}

	opts := codegen.Options{
		GoPackage:     c.goPkg,
		AlloyNext:     c.alloyNext,
		Source:        filepath.Base(c.regPath),
		BlockedValues: privacy.BlockedValuePatterns(),
	}
	if c.catalog {
		if _, err = stdout.Write(codegen.Catalog(reg, opts)); err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
		return exitOK
	}
	if c.outDir == "" {
		fmt.Fprintln(stderr, "-out is required")
		return exitUsage
	}
	files, err := codegen.Generate(reg, opts)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailed
	}
	if c.check {
		return checkFiles(c.outDir, files, stderr)
	}
	return writeFiles(c.outDir, files, stdout, stderr)
}

// reportExpired lists expired registry entries: on stdout with -expired (then
// the run is done), otherwise as warnings on stderr. It reports the exit code
// and whether the run ends here.
func reportExpired(c config, exp []registry.ExpiredEntry, stdout, stderr io.Writer) (int, bool) {
	if c.expired {
		var list bytes.Buffer
		for _, e := range exp {
			fmt.Fprintln(&list, e)
		}
		if _, err := stdout.Write(list.Bytes()); err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage, true
		}
		if c.failExpired && len(exp) > 0 {
			return exitFailed, true
		}
		return exitOK, true
	}
	for _, e := range exp {
		fmt.Fprintln(stderr, "expired:", e)
	}
	if c.failExpired && len(exp) > 0 {
		return exitFailed, true
	}
	return exitOK, false
}

// checkFiles compares files with what is in outDir and reports drift.
func checkFiles(outDir string, files map[string][]byte, stderr io.Writer) int {
	drift := 0
	for _, name := range codegen.Files() {
		path := filepath.Join(outDir, filepath.FromSlash(name))
		have, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(have, files[name]) {
			fmt.Fprintf(stderr, "out of date: %s (run telemetry-codegen)\n", path)
			drift++
		}
	}
	if drift > 0 {
		return exitFailed
	}
	return exitOK
}

// writeFiles writes files under outDir.
func writeFiles(outDir string, files map[string][]byte, stdout, stderr io.Writer) int {
	for _, name := range codegen.Files() {
		path := filepath.Join(outDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), genDirMode); err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
		//nolint:gosec // generated sources are committed and must be readable like any other source file.
		if err := os.WriteFile(path, files[name], genFileMode); err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
		if _, err := fmt.Fprintln(stdout, "wrote", path); err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
	}
	return exitOK
}
