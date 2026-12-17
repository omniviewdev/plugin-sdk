package baseline

import (
	"errors"
	"fmt"
	"go/token"
	"path/filepath"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"
)

// ErrLoad is returned (wrapped) when packages fail to load or type-check.
var ErrLoad = errors.New("package load errors")

// Config controls how Run loads packages.
type Config struct {
	// Dir is the directory packages are loaded from ("" for the working directory).
	Dir string
	// Root is the directory finding paths are made relative to ("" keeps absolute paths).
	Root string
	// BuildFlags are passed to the go command (for example "-tags=e2e").
	BuildFlags []string
}

// Run loads the packages matching patterns, runs analyzers over them and returns every
// diagnostic as a Finding, sorted. Packages that fail to load are reported as an error wrapping
// ErrLoad, since a partial run would silently drop findings.
func Run(analyzers []*analysis.Analyzer, cfg Config, patterns ...string) ([]Finding, error) {
	pcfg := &packages.Config{
		Mode:       packages.LoadAllSyntax,
		Dir:        cfg.Dir,
		BuildFlags: cfg.BuildFlags,
	}
	root := cfg.Root
	if root != "" {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("root: %w", err)
		}
		root = abs
	}
	pkgs, err := packages.Load(pcfg, patterns...)
	if err != nil {
		return nil, fmt.Errorf("load packages: %w", err)
	}
	if n := packages.PrintErrors(pkgs); n > 0 {
		return nil, fmt.Errorf("%w: %d", ErrLoad, n)
	}
	graph, err := checker.Analyze(analyzers, pkgs, nil)
	if err != nil {
		return nil, fmt.Errorf("analyze: %w", err)
	}

	var (
		findings []Finding
		errs     []error
	)
	for act := range graph.All() {
		if !act.IsRoot {
			continue
		}
		if act.Err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", act, act.Err))
			continue
		}
		for _, d := range act.Diagnostics {
			findings = append(findings, toFinding(act.Package.Fset, root, act.Analyzer.Name, d))
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	Sort(findings)
	return dedupe(findings), nil
}

func toFinding(fset *token.FileSet, root, analyzer string, d analysis.Diagnostic) Finding {
	pos := fset.Position(d.Pos)
	category := d.Category
	if category == "" {
		category = analyzer
	}
	return NewFinding(root, pos.Filename, pos.Line, pos.Column, category, d.Message)
}

// dedupe drops exact duplicates (same position and message), which arise when a file belongs to
// more than one loaded package variant. Input must be sorted.
func dedupe(fs []Finding) []Finding {
	out := fs[:0]
	for i, f := range fs {
		if i > 0 && f == fs[i-1] {
			continue
		}
		out = append(out, f)
	}
	return out
}
