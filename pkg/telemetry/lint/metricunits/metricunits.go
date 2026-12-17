// Package metricunits checks OpenTelemetry metric instruments for unit, bucket and naming
// mistakes, and finds instruments that are created but never recorded.
//
// Typical mistakes it catches: histograms in seconds on the SDK's default buckets (0..10000, sized
// for ms), so every sample lands in the first bucket; histograms without explicit bucket
// boundaries although the registry declares them; instruments that are registered but never
// recorded.
package metricunits

import (
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/otelx"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/registry"
)

const doc = `check metric instruments for unit, bucket and naming mistakes and dead instruments

Reports histograms in seconds without explicit bucket boundaries, buckets that do not fit the
unit, names that encode or contradict the unit, units that differ from the registry, values
recorded in the wrong unit (d.Seconds() into an ms histogram) and unexported instruments that are
never recorded in their package.`

// InstrumentFact records an instrument's name and unit on the variable or field that holds it, so
// recordings in other packages can be checked.
type InstrumentFact struct {
	Name string
	Unit string
	Kind string
}

// AFact marks InstrumentFact as an analysis.Fact.
func (*InstrumentFact) AFact() {}

// String describes the fact in analysistest expectations.
func (f *InstrumentFact) String() string { return fmt.Sprintf("instrument(%s, %s)", f.Name, f.Unit) }

// Analyzer is the metricunits analyzer.
var Analyzer = newAnalyzer() //nolint:gochecknoglobals // go/analysis analyzers are package-level singletons

// Units (UCUM, as OpenTelemetry uses them).
const (
	unitSeconds = "s"
	unitMillis  = "ms"
	unitMicros  = "us"
	unitNanos   = "ns"
	unitMinutes = "min"
	unitHours   = "h"
	unitBytes   = "By"
)

// Bucket bounds beyond which explicit boundaries look like they were written for the other unit.
const (
	maxPlausibleSecondsBucket = 100
	minPlausibleMillisBucket  = 10
)

// config holds the analyzer's flags.
type config struct {
	undeclared bool
}

func newAnalyzer() *analysis.Analyzer {
	cfg := &config{undeclared: true}
	a := &analysis.Analyzer{
		Name:      "metricunits",
		Doc:       doc,
		Run:       cfg.run,
		Requires:  []*analysis.Analyzer{inspect.Analyzer},
		FactTypes: []analysis.Fact{(*InstrumentFact)(nil)},
	}
	a.Flags.StringVar(&registry.Shared.Path, "registry", registry.DefaultPath, "telemetry registry YAML")
	a.Flags.BoolVar(&cfg.undeclared, "undeclared", true,
		"report metric names missing from the registry (when one is found)")
	return a
}

type created struct {
	mc        otelx.MeterCall
	unit      string
	unitKnown bool
	buckets   []float64
	hasBounds bool
	opaque    bool
}

type checker struct {
	*config

	pass *analysis.Pass
	rep  *otelx.Reporter
	reg  *registry.Registry // nil when no registry was found

	holders    map[types.Object]*created // var/field -> instrument created into it
	holderAt   map[types.Object]ast.Node
	recorded   map[types.Object]bool
	referenced map[types.Object]int
}

func (cfg *config) run(pass *analysis.Pass) (any, error) {
	ins, err := otelx.Inspector(pass)
	if err != nil {
		return nil, err
	}
	reg, err := registry.Shared.Find(otelx.PackageDir(pass))
	if err != nil && !errors.Is(err, registry.ErrNotFound) {
		return nil, err
	}
	c := &checker{
		config:     cfg,
		pass:       pass,
		rep:        otelx.NewReporter(pass),
		reg:        reg,
		holders:    map[types.Object]*created{},
		holderAt:   map[types.Object]ast.Node{},
		recorded:   map[types.Object]bool{},
		referenced: map[types.Object]int{},
	}

	// Pass 1: creation sites and the objects they are stored in.
	ins.WithStack([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, push bool, stack []ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && push {
			c.visitCreation(call, stack)
		}
		return true
	})

	// Pass 2: recordings and references.
	ins.Preorder([]ast.Node{(*ast.CallExpr)(nil), (*ast.Ident)(nil)}, func(n ast.Node) {
		switch x := n.(type) {
		case *ast.Ident:
			c.visitReference(x)
		case *ast.CallExpr:
			c.visitRecording(x)
		}
	})

	c.reportDead()
	return nil, nil //nolint:nilnil // go/analysis: this analyzer has no result
}

func (c *checker) visitCreation(call *ast.CallExpr, stack []ast.Node) {
	info := c.pass.TypesInfo
	mc, ok := otelx.AsMeterCall(info, call)
	if !ok {
		return
	}
	cr := parseOptions(info, mc)
	if !c.rep.Skip(call.Pos()) {
		c.checkCreation(cr)
	}
	obj, at := holderOf(info, call, stack)
	if obj == nil {
		return
	}
	c.holders[obj] = cr
	c.holderAt[obj] = at
	if isPkgLevelOrField(obj) {
		c.pass.ExportObjectFact(obj, &InstrumentFact{Name: cr.mc.Name, Unit: cr.unit, Kind: cr.mc.Kind})
	}
}

func (c *checker) visitReference(id *ast.Ident) {
	o := c.pass.TypesInfo.Uses[id]
	if o == nil {
		return
	}
	if at, ok := c.holderAt[o]; ok && at.Pos() <= id.Pos() && id.End() <= at.End() {
		return // the creation statement itself
	}
	c.referenced[o]++
}

func (c *checker) visitRecording(call *ast.CallExpr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Record" && sel.Sel.Name != "Add") || len(call.Args) < 2 {
		return
	}
	obj := otelx.ObjOf(c.pass.TypesInfo, sel.X)
	if obj == nil {
		return
	}
	c.recorded[obj] = true
	unit, name := "", ""
	if cr, known := c.holders[obj]; known && cr.unitKnown {
		unit, name = cr.unit, cr.mc.Name
	} else {
		var f InstrumentFact
		if c.pass.ImportObjectFact(obj, &f) {
			unit, name = f.Unit, f.Name
		}
	}
	if unit != "" && !c.rep.Skip(call.Pos()) {
		c.checkRecordedValue(call.Args[1], unit, name)
	}
}

// reportDead reports package-local instruments that are never recorded (exported ones may be
// recorded elsewhere; see cmd/deadinstruments for the whole-module check).
func (c *checker) reportDead() {
	for obj, cr := range c.holders {
		if obj.Exported() && isPkgLevelOrField(obj) {
			continue
		}
		if c.rep.Skip(c.holderAt[obj].Pos()) {
			continue
		}
		if cr.mc.Kind == otelx.KindObservable {
			// Observable instruments are used by being passed to RegisterCallback or observed.
			if c.referenced[obj] == 0 {
				c.rep.Reportf(cr.mc.Call, "dead-instrument",
					"observable instrument %q is never registered or observed", cr.mc.Name)
			}
			continue
		}
		if !c.recorded[obj] {
			c.rep.Reportf(cr.mc.Call, "dead-instrument",
				"instrument %q (held in %s) is created but never recorded in this package; delete it or record it",
				cr.mc.Name, obj.Name())
		}
	}
}

func isPkgLevelOrField(obj types.Object) bool {
	v, ok := obj.(*types.Var)
	if !ok {
		return false
	}
	return v.IsField() || (v.Parent() != nil && v.Parent() == v.Pkg().Scope())
}

// holderOf finds the variable or field the instrument is assigned to, and the node that assigns
// it. stack ends with call itself.
func holderOf(info *types.Info, call *ast.CallExpr, stack []ast.Node) (types.Object, ast.Node) {
	ancestors := stack[:len(stack)-1]
	i := len(ancestors) - 1
	for i >= 0 {
		if _, isParen := ancestors[i].(*ast.ParenExpr); !isParen {
			break
		}
		i--
	}
	if i < 0 {
		return nil, nil
	}
	switch p := ancestors[i].(type) {
	case *ast.AssignStmt:
		if obj := assignedTo(info, p, call); obj != nil {
			return obj, p
		}
	case *ast.ValueSpec:
		if len(p.Names) >= 1 {
			return info.Defs[p.Names[0]], p
		}
	case *ast.KeyValueExpr:
		if id, ok := p.Key.(*ast.Ident); ok && ast.Unparen(p.Value) == call && info.Uses[id] != nil {
			return info.Uses[id], p
		}
	}
	return nil, nil
}

// assignedTo returns the object an assignment stores call's result in.
func assignedTo(info *types.Info, assign *ast.AssignStmt, call *ast.CallExpr) types.Object {
	if len(assign.Lhs) == 0 {
		return nil
	}
	for j, r := range assign.Rhs {
		if ast.Unparen(r) != call {
			continue
		}
		if len(assign.Lhs) == len(assign.Rhs) {
			return otelx.ObjOf(info, assign.Lhs[j])
		}
		return otelx.ObjOf(info, assign.Lhs[0])
	}
	return nil
}

func parseOptions(info *types.Info, mc otelx.MeterCall) *created {
	c := &created{mc: mc}
	for _, o := range mc.Options {
		call, ok := ast.Unparen(o).(*ast.CallExpr)
		if !ok {
			c.opaque = true
			continue
		}
		switch {
		case otelx.IsPkgFunc(info, call, otelx.MetricPkg, "WithUnit") && len(call.Args) == 1:
			if u, isConst := otelx.ConstString(info, call.Args[0]); isConst {
				c.unit, c.unitKnown = u, true
			} else {
				c.opaque = true
			}
		case otelx.IsPkgFunc(info, call, otelx.MetricPkg, "WithExplicitBucketBoundaries"):
			c.hasBounds = true
			if call.Ellipsis.IsValid() {
				continue
			}
			for _, a := range call.Args {
				if f, isConst := otelx.ConstFloat(info, a); isConst {
					c.buckets = append(c.buckets, f)
				}
			}
		case otelx.IsPkgFunc(info, call, otelx.MetricPkg, "WithDescription"):
		default:
			c.opaque = true
		}
	}
	return c
}

func isTimeUnit(unit string) bool {
	switch unit {
	case unitSeconds, unitMillis, unitMicros, unitNanos, unitMinutes, unitHours:
		return true
	}
	return false
}

// nameSuffixUnit maps a trailing name segment to the unit it implies.
func nameSuffixUnit(seg string) (string, bool) {
	switch seg {
	case "ms", "millis", "milliseconds":
		return unitMillis, true
	case "seconds", "secs", "sec":
		return unitSeconds, true
	case "ns", "nanoseconds":
		return unitNanos, true
	case "us", "microseconds":
		return unitMicros, true
	case "bytes":
		return unitBytes, true
	}
	return "", false
}

// isTimeish reports whether a metric name's last segment says it measures a duration.
func isTimeish(last string) bool {
	switch last {
	case "duration", "latency", "elapsed", "rtt", "time":
		return true
	}
	return strings.HasSuffix(last, "duration")
}

func (c *checker) checkCreation(cr *created) {
	mc := cr.mc
	if mc.Name == "" {
		c.rep.Reportf(mc.NameExpr, "variable-name",
			"metric name is not a constant; declare it in the registry and use the generated constant")
		return
	}
	segs := registry.Split(mc.Name)
	last := ""
	if len(segs) > 0 {
		last = segs[len(segs)-1]
	}
	c.checkNameUnit(cr, last)
	if mc.Kind == otelx.KindHistogram {
		c.checkHistogram(cr, last)
	}
	c.checkRegistry(cr)
}

// checkNameUnit reports names that end in a unit.
func (c *checker) checkNameUnit(cr *created, last string) {
	mc := cr.mc
	implied, ok := nameSuffixUnit(last)
	if !ok {
		return
	}
	switch {
	case !cr.unitKnown && !cr.opaque:
		c.rep.Reportf(mc.NameExpr, "name-unit",
			"metric %q encodes unit %q in its name but sets no metric.WithUnit; put the unit in WithUnit and drop the suffix",
			mc.Name, implied)
	case cr.unitKnown && cr.unit != implied:
		c.rep.Reportf(mc.NameExpr, "name-unit",
			"metric %q name implies unit %q but metric.WithUnit(%q) is set", mc.Name, implied, cr.unit)
	case cr.unitKnown:
		c.rep.Reportf(mc.NameExpr, "name-unit",
			"metric %q repeats its unit in the name; OTel names carry the unit only in WithUnit and "+
				"the Prometheus translation adds the _%s suffix itself",
			mc.Name, promSuffix(cr.unit))
	}
}

// checkHistogram reports histograms with a missing or implausible unit or buckets.
func (c *checker) checkHistogram(cr *created, last string) {
	mc := cr.mc
	switch {
	case !cr.unitKnown && !cr.opaque:
		c.rep.Reportf(mc.NameExpr, "missing-unit",
			"histogram %q has no metric.WithUnit; bucket boundaries cannot be interpreted", mc.Name)
	case cr.unitKnown && isTimeish(last) && !isTimeUnit(cr.unit):
		c.rep.Reportf(mc.NameExpr, "missing-unit",
			"histogram %q looks like a duration but its unit is %q", mc.Name, cr.unit)
	}
	coarse := cr.unit == unitSeconds || cr.unit == unitMinutes || cr.unit == unitHours
	if cr.unitKnown && coarse && !cr.hasBounds {
		c.rep.Reportf(mc.NameExpr, "seconds-default-buckets",
			"histogram %q is in %q but has no metric.WithExplicitBucketBoundaries: the SDK default buckets "+
				"(0,5,10,25,...,10000) are sized for ms, so almost every sample falls in the first bucket; "+
				"record in ms or pass explicit boundaries",
			mc.Name, cr.unit)
	}
	if len(cr.buckets) == 0 || !cr.unitKnown {
		return
	}
	hi := slices.Max(cr.buckets)
	switch {
	case cr.unit == unitSeconds && hi >= maxPlausibleSecondsBucket:
		c.rep.Reportf(mc.NameExpr, "bucket-unit-mismatch",
			"histogram %q is in seconds but its largest bucket is %g (looks like ms)", mc.Name, hi)
	case cr.unit == unitMillis && hi <= minPlausibleMillisBucket:
		c.rep.Reportf(mc.NameExpr, "bucket-unit-mismatch",
			"histogram %q is in ms but its largest bucket is %g (looks like seconds)", mc.Name, hi)
	}
}

// checkRegistry compares the creation site with the registry declaration.
func (c *checker) checkRegistry(cr *created) {
	if c.reg == nil {
		return
	}
	mc := cr.mc
	decl, ok := c.reg.Metric(mc.Name)
	if !ok {
		if c.undeclared {
			c.rep.Reportf(mc.NameExpr, "undeclared-metric", "metric %q is not declared in the telemetry registry", mc.Name)
		}
		return
	}
	if decl.Unit != "" && cr.unitKnown && decl.Unit != cr.unit {
		c.rep.Reportf(mc.NameExpr, "registry-mismatch",
			"metric %q has unit %q but the registry declares %q", mc.Name, cr.unit, decl.Unit)
	}
	if decl.Instrument != "" && !instrumentMatches(decl.Instrument, mc) {
		c.rep.Reportf(mc.NameExpr, "registry-mismatch",
			"metric %q is created as a %s but the registry declares %s", mc.Name, mc.Kind, decl.Instrument)
	}
	if mc.Kind == otelx.KindHistogram && len(decl.Buckets) > 0 && !cr.hasBounds && !cr.opaque {
		c.rep.Reportf(mc.NameExpr, "registry-mismatch",
			"registry declares buckets %v for %q but the creation site passes no metric.WithExplicitBucketBoundaries",
			decl.Buckets, mc.Name)
	}
}

// instrumentMatches reports whether the registry's instrument names the kind mc creates. The
// registry spells instruments as pkg/telemetry/registry does (counter, updown_counter, histogram,
// gauge) and declares an observable instrument by its synchronous counterpart, so an
// Int64ObservableCounter matches counter; the lint's own spellings (updowncounter, observable) are
// accepted too.
func instrumentMatches(declared string, mc otelx.MeterCall) bool {
	d := strings.ReplaceAll(declared, "_", "")
	if d == mc.Kind {
		return true
	}
	if mc.Kind != otelx.KindObservable {
		return false
	}
	switch {
	case strings.Contains(mc.Method, "UpDownCounter"):
		return d == otelx.KindUpDownCounter
	case strings.Contains(mc.Method, "Counter"):
		return d == otelx.KindCounter
	case strings.Contains(mc.Method, "Gauge"):
		return d == otelx.KindGauge
	}
	return false
}

func promSuffix(unit string) string {
	switch unit {
	case unitBytes:
		return "bytes"
	case unitSeconds:
		return "seconds"
	case unitMillis:
		return "milliseconds"
	}
	return unit
}

// checkRecordedValue flags a duration converted to the wrong unit for the instrument.
func (c *checker) checkRecordedValue(v ast.Expr, unit, name string) {
	if !isTimeUnit(unit) {
		return
	}
	got := durationUnit(c.pass.TypesInfo, v)
	if got == "" || got == unit {
		return
	}
	c.rep.Reportf(v, "unit-conversion", "value recorded into %q (unit %q) is a duration in %q", name, unit, got)
}

// durationUnit returns the unit a value expression converts a time.Duration to.
func durationUnit(info *types.Info, v ast.Expr) string {
	v = ast.Unparen(v)
	call, ok := v.(*ast.CallExpr)
	if !ok {
		// Arithmetic such as float64(d)/1e6: the author handled the scale.
		return ""
	}
	// Conversion: float64(d) or int64(time.Since(t)) gives nanoseconds.
	if tv, isType := info.Types[call.Fun]; isType && tv.IsType() && len(call.Args) == 1 {
		if otelx.IsNamed(info.TypeOf(call.Args[0]), "time", "Duration") {
			return unitNanos
		}
		return durationUnit(info, call.Args[0])
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !otelx.IsNamed(info.TypeOf(sel.X), "time", "Duration") {
		return ""
	}
	switch sel.Sel.Name {
	case "Seconds":
		return unitSeconds
	case "Milliseconds":
		return unitMillis
	case "Microseconds":
		return unitMicros
	case "Nanoseconds":
		return unitNanos
	case "Minutes":
		return unitMinutes
	case "Hours":
		return unitHours
	}
	return ""
}
