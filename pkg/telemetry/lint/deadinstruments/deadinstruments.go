// Package deadinstruments finds OpenTelemetry metric instruments that are created but never
// recorded anywhere in a set of loaded packages. It complements the metricunits analyzer, which
// sees one package at a time and so skips exported instruments.
//
// Objects are matched across packages by (package path, objectpath), so packages type-checked
// from source and packages seen through export data agree.
package deadinstruments

import (
	"fmt"
	"go/ast"
	"go/types"
	"sort"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/objectpath"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/otelx"
)

// Category is the finding category, shared with the metricunits analyzer.
const Category = "dead-instrument"

// Finding is one instrument that is never recorded (or, for observable instruments, never
// referenced after its creation).
type Finding struct {
	// Pos is the file:line:column of the instrument's creation call.
	Pos string
	// Kind is the instrument kind (counter, histogram, observable, ...).
	Kind string
	// Name is the metric name, or "" when it is not constant.
	Name string
	// Holder is the variable or field the instrument is stored in.
	Holder string
}

// String formats the finding as "pos: dead-instrument: message".
func (f Finding) String() string {
	if f.Kind == "observable" {
		return fmt.Sprintf("%s: %s: observable %q (%s) is never registered or observed",
			f.Pos, Category, f.Name, f.Holder)
	}
	return fmt.Sprintf("%s: %s: %s %q (%s) is never recorded in the loaded packages",
		f.Pos, Category, f.Kind, f.Name, f.Holder)
}

// Result is the outcome of Find.
type Result struct {
	// Findings are the dead instruments, sorted by position.
	Findings []Finding
	// Instruments is the number of instruments created in the loaded packages.
	Instruments int
}

type objKey struct{ pkg, path string }

type index struct {
	created    map[objKey]Finding
	recorded   map[objKey]bool
	referenced map[objKey]int
}

func keyOf(obj types.Object) (objKey, bool) {
	if obj == nil || obj.Pkg() == nil {
		return objKey{}, false
	}
	p, err := objectpath.For(obj)
	if err != nil {
		return objKey{}, false // local variables have no object path; metricunits covers them
	}
	return objKey{obj.Pkg().Path(), string(p)}, true
}

// Find reports the instruments created in pkgs that are never recorded in pkgs. Load pkgs with
// at least packages.LoadSyntax.
func Find(pkgs []*packages.Package) Result {
	idx := &index{
		created:    map[objKey]Finding{},
		recorded:   map[objKey]bool{},
		referenced: map[objKey]int{},
	}
	for _, p := range pkgs {
		if p.TypesInfo == nil {
			continue
		}
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				idx.visit(p, n)
				return true
			})
		}
	}

	var out []Finding
	for k, in := range idx.created {
		switch {
		case in.Kind == "observable":
			if idx.referenced[k] <= 1 { // the assignment itself
				out = append(out, in)
			}
		case !idx.recorded[k]:
			out = append(out, in)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return Result{Findings: out, Instruments: len(idx.created)}
}

func (idx *index) visit(p *packages.Package, n ast.Node) {
	info := p.TypesInfo
	switch x := n.(type) {
	case *ast.AssignStmt:
		idx.visitAssign(p, x)
	case *ast.CallExpr:
		sel, ok := x.Fun.(*ast.SelectorExpr)
		if ok && (sel.Sel.Name == "Record" || sel.Sel.Name == "Add") {
			if k, found := keyOf(otelx.ObjOf(info, sel.X)); found {
				idx.recorded[k] = true
			}
		}
	case *ast.Ident:
		if k, found := keyOf(info.Uses[x]); found {
			idx.referenced[k]++
		}
	}
}

func (idx *index) visitAssign(p *packages.Package, x *ast.AssignStmt) {
	for i, r := range x.Rhs {
		call, ok := ast.Unparen(r).(*ast.CallExpr)
		if !ok {
			continue
		}
		mc, ok := otelx.AsMeterCall(p.TypesInfo, call)
		if !ok {
			continue
		}
		lhs := x.Lhs[0]
		if len(x.Lhs) == len(x.Rhs) {
			lhs = x.Lhs[i]
		}
		if k, found := keyOf(otelx.ObjOf(p.TypesInfo, lhs)); found {
			idx.created[k] = Finding{
				Pos:    p.Fset.Position(call.Pos()).String(),
				Kind:   mc.Kind,
				Name:   mc.Name,
				Holder: types.ExprString(lhs),
			}
		}
	}
}
