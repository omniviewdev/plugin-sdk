// Command deadinstruments finds OpenTelemetry metric instruments that are created but never
// recorded anywhere in the loaded packages. It complements the metricunits analyzer, which can
// only see one package at a time and so skips exported instruments.
//
//	deadinstruments [-tags=...] [-test] ./...
//
// Exit status is 3 when dead instruments are found, 1 when the packages cannot be loaded.
package main

import (
	"flag"
	"fmt"
	"os"

	"golang.org/x/tools/go/packages"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/deadinstruments"
)

const (
	exitLoadError = 1
	exitFindings  = 3
	maxLoadErrors = 10
)

func main() {
	os.Exit(run())
}

func run() int {
	tags := flag.String("tags", "", "build tags")
	tests := flag.Bool("test", false, "include test files when looking for recordings")
	flag.Parse()

	cfg := &packages.Config{Mode: packages.LoadSyntax, Tests: *tests}
	if *tags != "" {
		cfg.BuildFlags = []string{"-tags=" + *tags}
	}
	pkgs, err := packages.Load(cfg, flag.Args()...)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitLoadError
	}
	loadErrs := 0
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			if loadErrs < maxLoadErrors {
				fmt.Fprintln(os.Stderr, "load:", e)
			}
			loadErrs++
		}
	})

	res := deadinstruments.Find(pkgs)
	for _, f := range res.Findings {
		fmt.Fprintln(os.Stdout, f.String())
	}
	fmt.Fprintf(os.Stderr, "deadinstruments: %d instruments, %d dead, %d package load errors\n",
		res.Instruments, len(res.Findings), loadErrs)
	if len(res.Findings) > 0 {
		return exitFindings
	}
	return 0
}
