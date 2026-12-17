package otelx

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
	"unicode"

	"golang.org/x/tools/go/analysis"
)

// IgnoreDirective is the comment that suppresses a finding on its own line or the next line:
//
//	//telemetrylint:ignore <category>[,<category>] <reason>
//
// A reason is required; a directive without one is itself reported.
const IgnoreDirective = "//telemetrylint:ignore"

// CategoryDirective is the category of a malformed ignore directive.
const CategoryDirective = "directive"

// Reporter filters diagnostics: it skips _test.go and generated files and honours ignore
// directives. Category is copied into analysis.Diagnostic.Category so findings can be counted.
type Reporter struct {
	pass    *analysis.Pass
	ignores map[string]map[int][]string // filename -> line -> categories
	skip    map[string]bool             // filenames to skip
}

// NewReporter indexes the pass's files.
func NewReporter(pass *analysis.Pass) *Reporter {
	r := &Reporter{pass: pass, ignores: map[string]map[int][]string{}, skip: map[string]bool{}}
	for _, f := range pass.Files {
		name := pass.Fset.Position(f.FileStart).Filename
		if strings.HasSuffix(name, "_test.go") || ast.IsGenerated(f) {
			r.skip[name] = true
			continue
		}
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				r.indexDirective(name, c)
			}
		}
	}
	return r
}

// indexDirective records the categories an ignore directive suppresses on its own line and the
// next, or reports the directive when it lacks a category or a reason.
func (r *Reporter) indexDirective(filename string, c *ast.Comment) {
	if !strings.HasPrefix(c.Text, IgnoreDirective) {
		return
	}
	rest := strings.TrimSpace(strings.TrimPrefix(c.Text, IgnoreDirective))
	sep := strings.IndexFunc(rest, unicode.IsSpace) // rest is trimmed: a reason follows any space
	if sep < 0 {
		r.pass.Report(analysis.Diagnostic{
			Pos:      c.Slash,
			Category: CategoryDirective,
			Message:  "telemetrylint:ignore needs a category and a reason",
		})
		return
	}
	line := r.pass.Fset.Position(c.Slash).Line
	if r.ignores[filename] == nil {
		r.ignores[filename] = map[int][]string{}
	}
	cats := strings.Split(rest[:sep], ",")
	r.ignores[filename][line] = append(r.ignores[filename][line], cats...)
	r.ignores[filename][line+1] = append(r.ignores[filename][line+1], cats...)
}

// Skip reports whether pos is in a file the analyzers ignore.
func (r *Reporter) Skip(pos token.Pos) bool {
	return r.skip[r.pass.Fset.Position(pos).Filename]
}

// Reportf reports a finding unless suppressed.
func (r *Reporter) Reportf(rng analysis.Range, category, format string, args ...any) {
	p := r.pass.Fset.Position(rng.Pos())
	if r.skip[p.Filename] {
		return
	}
	for _, c := range r.ignores[p.Filename][p.Line] {
		if c == category || c == "all" || c == r.pass.Analyzer.Name {
			return
		}
	}
	r.pass.Report(analysis.Diagnostic{
		Pos:      rng.Pos(),
		End:      rng.End(),
		Category: category,
		Message:  fmt.Sprintf("%s: %s", category, fmt.Sprintf(format, args...)),
	})
}
