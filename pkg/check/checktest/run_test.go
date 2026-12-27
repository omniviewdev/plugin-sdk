package checktest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/checktest"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// recorder keeps what Run reports.
type recorder struct{ failures []string }

func (*recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func base(name string) check.Check {
	return check.Check{
		ID: "demo/" + name, Version: "1.0.0", Title: "Widget has failed",
		Category: check.CategoryReliability, Severity: severity.Warning, Maturity: check.MaturityStable,
		Target: check.Target{Provider: "demo", Type: "widget"},
		When:   `self.facts.status == "failed"`,
		Tests:  &check.Tests{Fires: []string{"f.yaml"}, Clears: []string{"f.yaml"}, Unknown: []string{"f.yaml"}},
	}
}

func failed() check.Check {
	data := base("widget.failed")
	data.Evidence = map[string]string{"status": "self.facts.status"}
	data.Message = "it is {evidence.status}"
	return data
}

const header = `types:
- type: widget
  displayName: Widget
  identityDimensions: [{name: namespace, allowEmpty: false}]
  queryDimensions: [{name: namespace, allowEmpty: false}]
  representations: []
  capabilities: []
  acquireOnConnect: false
  environment: [{scheme: fixture.cluster.v1, id: c1, strength: strong}]
  facts: [{name: status, kind: string}, {name: restarts, kind: number}]
now: 2026-12-01T00:00:00Z
`

const subjects = `subjects:
- {id: bad, type: widget, address: {id: bad, scope: {namespace: default}}, facts: {status: failed}}
- {id: good, type: widget, address: {id: good, scope: {namespace: default}}, facts: {status: ok}}
- {id: mute, type: widget, address: {id: mute, scope: {namespace: default}}, facts: {}}
`

const expect = `expect:
- {subject: bad, check: demo/widget.failed, outcome: fire, message: it is failed, evidence: {status: failed}}
- {subject: good, check: demo/widget.failed, outcome: clear}
- {subject: mute, check: demo/widget.failed, outcome: unknown, reason: missing}
`

func run(t *testing.T, files map[string]string, checks ...check.Check) []string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &recorder{failures: nil}
	checktest.Run(r, []check.Pack{{Schema: check.PackSchema, Checks: checks}}, dir)
	return r.failures
}

// wants asks that exactly one failure holds every one of the parts.
func wants(t *testing.T, name string, failures []string, parts ...string) {
	t.Helper()
	if len(failures) != 1 {
		t.Errorf("%s: %d failures: %q", name, len(failures), failures)
		return
	}
	for _, part := range parts {
		if !strings.Contains(failures[0], part) {
			t.Errorf("%s: %q does not say %q", name, failures[0], part)
		}
	}
}

func TestAFixtureThatHoldsPasses(t *testing.T) {
	if got := run(t, map[string]string{"f.yaml": header + subjects + expect}, failed()); len(got) != 0 {
		t.Error(got)
	}
}

func TestAnExpectationThatDoesNotHoldFails(t *testing.T) {
	for name, row := range map[string]struct {
		from, to string
		parts    []string
	}{
		"outcome": {
			"subject: good, check: demo/widget.failed, outcome: clear",
			"subject: good, check: demo/widget.failed, outcome: fire",
			[]string{"f.yaml", "good", "demo/widget.failed", "fire", "clear"},
		},
		"reason":      {"reason: missing", "reason: invalid", []string{"mute", "invalid", "missing"}},
		"message":     {"message: it is failed", "message: it is fine", []string{"message", "it is fine", "it is failed"}},
		"evidence":    {"evidence: {status: failed}", "evidence: {status: ok}", []string{"evidence", "status"}},
		"fingerprint": {"message: it is failed", "fingerprint: abc", []string{"fingerprint", "abc"}},
		"links": {
			"message: it is failed", "links: [{kind: causes, subject: good, check: demo/widget.failed}]",
			[]string{"link"},
		},
		"no subject": {"subject: good,", "subject: gone,", []string{"gone"}},
	} {
		content := header + subjects + strings.Replace(expect, row.from, row.to, 1)
		got := run(t, map[string]string{"f.yaml": content}, failed())
		if name == "no subject" {
			// The result of the subject that was renamed is then not expected, so nothing expected clears.
			if len(got) != 3 {
				t.Errorf("%s: %q", name, got)
				continue
			}
			got = got[:1]
		}
		wants(t, name, got, row.parts...)
	}
}

// What a fixture does not expect of a check that names it is a failure.
func TestAResultThatIsNotExpectedFails(t *testing.T) {
	content := header + subjects + strings.Replace(expect,
		"- {subject: good, check: demo/widget.failed, outcome: clear}\n", "", 1)
	got := run(t, map[string]string{"f.yaml": content}, failed())
	if len(got) != 2 {
		t.Fatalf("%q", got)
	}
}

func TestACheckWithoutTheThreeFixturesFails(t *testing.T) {
	for name, change := range map[string]func(*check.Tests){
		"fires":   func(s *check.Tests) { s.Fires = nil },
		"clears":  func(s *check.Tests) { s.Clears = nil },
		"unknown": func(s *check.Tests) { s.Unknown = nil },
	} {
		data := failed()
		change(data.Tests)
		wants(t, name, run(t, map[string]string{"f.yaml": header + subjects + expect}, data), name, data.ID)
	}
	data := failed()
	data.Tests = nil
	if got := run(t, nil, data); len(got) != 3 {
		t.Errorf("no tests: %q", got)
	}
}

func TestAFixtureThatIsNotWhatItSaysFails(t *testing.T) {
	for name, row := range map[string]struct {
		from, to string
		parts    []string
	}{
		"a member of the file": {"now:", "nwo: 1\nnow:", []string{"f.yaml", "nwo"}},
		"a member of a subject": {
			"facts: {status: ok}", "facts: {status: ok}, bodyy: {}", []string{"f.yaml", "subjects[1]", "bodyy"},
		},
		"a member of its case": {"facts: {status: ok}", "Facts: {status: ok}", []string{"subjects[1]", "Facts"}},
		"a member of a type":   {"displayName: Widget", "displayNam: Widget", []string{"f.yaml", "types[0]"}},
		"an undeclared fact": {
			"facts: {status: ok}", "facts: {status: ok, statuz: x}", []string{"subjects[1]", "statuz"},
		},
		"a fact of another kind": {"facts: {status: ok}", "facts: {status: 3}", []string{"subjects[1]", "status"}},
		"a binding no check has": {
			"facts: {status: ok}", "facts: {status: ok}, bindings: {ownr: {count: 1}}", []string{"ownr"},
		},
		"no strong environment": {"strength: strong", "strength: weak", []string{"environment"}},
		"no now":                {"now: 2026-12-01T00:00:00Z\n", "", []string{"now"}},
		"an unknown type":       {"id: good, type: widget", "id: good, type: gadget", []string{"gadget"}},
		"params of no check":    {"now:", "params: {demo/nope: {a: 1}}\nnow:", []string{"demo/nope"}},
	} {
		content := strings.Replace(header+subjects+expect, row.from, row.to, 1)
		got := run(t, map[string]string{"f.yaml": content}, failed())
		if len(got) == 0 {
			t.Errorf("%s: no failure", name)
			continue
		}
		wants(t, name, got[:1], row.parts...)
	}
}

func TestAFixtureOutsideTheDirectoryIsNotRead(t *testing.T) {
	data := failed()
	data.Tests.Fires = []string{"../f.yaml"}
	got := run(t, map[string]string{"f.yaml": header + subjects + expect}, data)
	if len(got) == 0 {
		t.Fatal("no failure")
	}
}

// A wrong kind of a fact only advises the evaluator, and fails a test of the pack.
func TestAnAdviceOfATypeFails(t *testing.T) {
	data := failed()
	data.When = `self.facts.status == "failed" && self.facts.restarts != "3"`
	got := run(t, map[string]string{"f.yaml": header + subjects + expect}, data)
	found := 0
	for _, failure := range got {
		if strings.Contains(failure, "another kind") && strings.Contains(failure, data.ID) {
			found++
		}
	}
	if found != 1 {
		t.Errorf("%q", got)
	}
}

func cause() check.Check {
	data := base("widget.cause")
	data.Class = "widget.cause"
	data.When = `self.facts.status == "failed"`
	data.Bind = map[string]check.Binding{"owners": {Related: &check.Related{
		Follow: []check.Hop{{Rel: "owns", Dir: check.DirectionIn}},
	}}}
	data.Explains = []check.Explain{{Class: "widget.effect", Via: "owners", Reason: "it owns them"}}
	return data
}

func effect() check.Check {
	data := base("widget.effect")
	data.Class = "widget.effect"
	data.When = `self.facts.status == "slow"`
	return data
}

const linked = `subjects:
- id: bad
  type: widget
  address: {id: bad, scope: {namespace: default}}
  facts: {status: failed}
  bindings: {owners: {related: [{subject: slow, relation: owns, direction: in}]}}
- {id: slow, type: widget, address: {id: slow, scope: {namespace: default}}, facts: {status: slow}}
- {id: mute, type: widget, address: {id: mute, scope: {namespace: default}}, facts: {}}
expect:
- subject: bad
  check: demo/widget.cause
  outcome: fire
  links: [{kind: causes, subject: slow, check: demo/widget.effect}]
- {subject: slow, check: demo/widget.cause, outcome: clear}
- {subject: mute, check: demo/widget.cause, outcome: unknown, reason: missing}
- {subject: bad, check: demo/widget.effect, outcome: clear}
- {subject: slow, check: demo/widget.effect, outcome: fire}
- {subject: mute, check: demo/widget.effect, outcome: unknown, reason: missing}
`

func TestTheLinksOfAFixtureAreHeld(t *testing.T) {
	// The subjects without bindings cannot read them: the predicate needs none, so each judges.
	if got := run(t, map[string]string{"f.yaml": header + linked}, cause(), effect()); len(got) != 0 {
		t.Error(got)
	}
	missing := strings.Replace(linked, "bindings: {owners: {related: [{subject: slow, relation: owns, direction: in}]}}",
		"bindings: {owners: {status: unavailable}}", 1)
	got := run(t, map[string]string{"f.yaml": header + missing}, cause(), effect())
	if len(got) == 0 {
		t.Error("a binding that cannot be read passed")
	}
	// A reason that is expected is held filled.
	reasoned := cause()
	reasoned.Explains[0].Reason = "it is {self.facts.status}"
	expected := strings.Replace(linked, "  outcome: fire\n", "  outcome: fire\n  reasons: [it is failed]\n", 1)
	if said := run(t, map[string]string{"f.yaml": header + expected}, reasoned, effect()); len(said) != 0 {
		t.Error(said)
	}
	other := strings.Replace(expected, "[it is failed]", "[it is slow]", 1)
	wants(t, "another reason", run(t, map[string]string{"f.yaml": header + other}, reasoned, effect()),
		"reasons", "it is failed", "it is slow")
	// A binding is given no more objects than its max.
	bounded := cause()
	bounded.Bind["owners"].Related.Max = 1
	twice := strings.Replace(linked, "related: [{subject: slow, relation: owns, direction: in}]",
		"related: [{subject: slow, relation: owns, direction: in}, {subject: mute, relation: owns, direction: in}]", 1)
	said := run(t, map[string]string{"f.yaml": header + twice}, bounded, effect())
	if !slices.ContainsFunc(said, func(f string) bool { return strings.Contains(f, "gives at most 1") }) {
		t.Errorf("max: %q", said)
	}
	// The check fires and reaches nothing: only the link is missing.
	none := strings.Replace(linked, "related: [{subject: slow, relation: owns, direction: in}]", "related: []", 1)
	wants(t, "no link", run(t, map[string]string{"f.yaml": header + none}, cause(), effect()), "links", "slow")
}
