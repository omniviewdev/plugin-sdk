package eval

import (
	"encoding/json"
	"maps"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

func bare(data check.Check) *Check {
	return &Check{data: data, label: data.ID, template: parseTemplate(data.Message)}
}

// overNodes is a predicate with a fact test whose AST has more nodes than the profile admits, in fewer bytes than it
// admits.
func overNodes() string {
	return `has(self.facts.kind) && [` + strings.Repeat("1,", celprofile.MaxNodes) + `1].size() > 0`
}

func TestAnchorsComeOnlyFromAnAdmittedPredicate(t *testing.T) {
	c := bare(check.Check{ID: "demo/a", When: overNodes()})
	var errs problems
	c.readSet(&errs)
	if len(c.anchors) != 0 {
		t.Fatalf("a refused predicate was parsed again: anchors = %+v", c.anchors)
	}
}

func TestReadSetRefusesWhatDoesNotParse(t *testing.T) {
	for field, data := range map[string]check.Check{
		"when":       {ID: "demo/a", When: "self.facts.a =="},
		"evidence.*": {ID: "demo/a", When: "true", Evidence: map[string]string{"x": "self.facts.a +"}},
	} {
		c := bare(data)
		for name, expression := range data.Evidence {
			c.evidence = append(c.evidence, evidenceSource{name: name, expression: expression})
		}
		var errs problems
		c.readSet(&errs)
		found := errs.kept
		if len(found) != 1 || found[0].Field != field || !strings.Contains(found[0].Message, "syntax error") {
			t.Errorf("%s: problems = %v", field, found)
		}
	}
}

func TestOverrideErrorsHoldNoText(t *testing.T) {
	const secret = "s3cr3t"
	set, err := newParamSet(map[string]check.Param{"limit": integerDefault("3")})
	if err != nil {
		t.Fatal(err)
	}
	for _, overrides := range []map[string]json.RawMessage{
		{secret + "\x1b[31m\n": json.RawMessage("1")},
		{"limit": json.RawMessage(`"` + secret + `"`)},
		{"limit": json.RawMessage(secret)},
	} {
		_, err = set.bind(overrides)
		if err == nil {
			t.Fatalf("%q is bound", overrides)
		}
		if text := err.Error(); strings.Contains(text, secret) || strings.ContainsAny(text, "\x1b\n") ||
			strings.Contains(text, "limit") {
			t.Errorf("the error holds text of the override: %q", text)
		}
	}
}

func valid(change func(*check.Check)) check.Check {
	data := check.Check{
		ID: "demo/a", Version: "1.0.0", Title: "A", Category: check.CategoryReliability, Severity: severity.Warning,
		Maturity: check.MaturityStable, Target: check.Target{Provider: "demo", Type: "widget"}, When: "true",
	}
	change(&data)
	return data
}

func integerDefault(value string) check.Param {
	return check.Param{Schema: action.SchemaProperty{Type: action.SchemaInteger}, Default: json.RawMessage(value)}
}

func TestIntegersAreBoundExactly(t *testing.T) {
	for value, want := range map[string]int64{
		"9007199254740993.0": 9007199254740993, "90071992547409930e-1": 9007199254740993,
		"9.223372036854775807e18": 9223372036854775807, "-9223372036854775808.0": -9223372036854775808,
		"0.0": 0, "12e2": 1200,
		// Not integral, or too large, as written: read through a float64, as the host reads it.
		"9007199254740993.5": 9007199254740994, "1e-999999999": 0, "-9223372036854775809.0": -9223372036854775808,
		"-9223372036854776000": -9223372036854775808,
	} {
		if got, err := integerValue(json.Number(value)); err != nil || got != want {
			t.Errorf("%s = %d, %v, want %d", value, got, err, want)
		}
	}
	for _, value := range []string{"1.5", "9223372036854775808.0", "1e19", "1e999999999"} {
		if got, err := integerValue(json.Number(value)); err == nil {
			t.Errorf("%s = %d, want a refusal", value, got)
		}
	}
	// A declared integer that does not fit is refused however it is written. A number that no schema types is then
	// a double, as the host binds it, in every spelling.
	typed := action.SchemaProperty{Type: action.SchemaInteger}
	for value, double := range map[string]float64{
		"18446744073709551615": 1 << 64, "18446744073709551615.0": 1 << 64, "1.8446744073709551615e19": 1 << 64,
		"184467440737095516150e-1": 1 << 64, "1e300": 1e300,
	} {
		if got, err := nativeValue(typed, json.Number(value)); err == nil {
			t.Errorf("typed %s = %v, want a refusal", value, got)
		}
		if got, err := dynamicValue(json.Number(value)); err != nil || got != double {
			t.Errorf("untyped %s = %v, %v, want the double %v", value, got, err, double)
		}
	}
	for _, value := range []string{"1200", "1200.0", "12e2"} {
		if got, err := dynamicValue(json.Number(value)); err != nil || got != int64(1200) {
			t.Errorf("untyped %s = %T %v, %v, want the integer 1200", value, got, got, err)
		}
	}
}

// A default is read from the text of a pack as the host reads it. The decoder reads a number that is not written
// as an integer through a float64, so the digits that reach the binding are not always those of the file. The
// lines named are those of the host's backend/pkg/checks/bind.go.
func TestDefaultsOfAPackFileBindAsTheHostBindsThem(t *testing.T) {
	const file = `schema: omniview.checks/v1
checks:
  - id: demo/a
    version: 1.0.0
    title: A
    category: reliability
    severity: warning
    maturity: stable
    target: { provider: demo, type: widget }
    params:
      p: { schema: SCHEMA, default: DEFAULT }
    when: "true"
`
	for _, row := range []struct {
		schema, value string
		// want is nil for a default that the host refuses.
		want any
	}{
		// The decoder gives -9223372036854776000. Line 505 reads it as -2^63, which line 507 admits.
		{"{ type: integer }", "-9223372036854775808.0", int64(math.MinInt64)},
		// Line 502 reads it.
		{"{ type: integer }", "9223372036854775807", int64(math.MaxInt64)},
		// The decoder gives 9007199254740992, which line 502 reads.
		{"{ type: integer }", "9007199254740993.0", int64(9007199254740992)},
		// Line 507 refuses it.
		{"{ type: integer }", "18446744073709551615", nil},
		// Line 507 refuses 1e+300 as an integer, and line 491 binds it through line 514.
		{"{ type: array }", "[1e300]", []any{1e300}},
		// The decoder gives 1200, which line 489 binds.
		{"{ type: array }", "[12e2]", []any{int64(1200)}},
	} {
		text := strings.NewReplacer("SCHEMA", row.schema, "DEFAULT", row.value).Replace(file)
		pack, err := check.DecodePack([]byte(text))
		if err != nil {
			t.Fatalf("%s: %v", row.value, err)
		}
		lib, issues := Compile("demo", pack)
		switch {
		case row.want == nil:
			if len(lib.checks) != 0 {
				t.Errorf("%s is admitted", row.value)
			}
		case len(issues) != 0:
			t.Errorf("%s: %v", row.value, issues)
		case !reflect.DeepEqual(lib.checks[0].params.defaults["p"], row.want):
			t.Errorf("%s binds %#v, want %#v", row.value, lib.checks[0].params.defaults["p"], row.want)
		}
	}
}

// The params of a compiled check are bound to the types of their schemas.
func TestDefaultsAreBoundToTheirTypes(t *testing.T) {
	lib, issues := Compile("demo", check.Pack{Schema: check.PackSchema, Checks: []check.Check{
		valid(func(c *check.Check) {
			c.Params = map[string]check.Param{
				"limit": integerDefault("9007199254740993.0"),
				"ratio": {Schema: action.SchemaProperty{Type: action.SchemaNumber}, Default: json.RawMessage("2")},
			}
		}),
	}})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	want := map[string]any{"limit": int64(9007199254740993), "ratio": float64(2)}
	if got := lib.checks[0].params.defaults; !maps.Equal(got, want) {
		t.Fatalf("defaults = %v, want %v", got, want)
	}
}

func TestARepeatedPlaceholderIsCompiledOnce(t *testing.T) {
	lib, issues := Compile("demo", check.Pack{Schema: check.PackSchema, Checks: []check.Check{
		valid(func(c *check.Check) { c.Message = "{self.facts.a} and {self.facts.a}" }),
	}})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	program, _ := lib.checks[0].Program(Env{})
	if program.segments[0].prog != program.segments[2].prog {
		t.Fatal("the same path has two programs")
	}
}
