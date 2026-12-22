package checktest_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// says asks that one of the failures holds every one of the parts.
func says(t *testing.T, name string, failures []string, parts ...string) {
	t.Helper()
next:
	for _, failure := range failures {
		for _, part := range parts {
			if !strings.Contains(failure, part) {
				continue next
			}
		}
		return
	}
	t.Errorf("%s: no failure says %q: %q", name, parts, failures)
}

// An open part is one of the check's parts whether or not the pack names their kind.
func TestAnOpenPartIsTheSameAsAnEvaluatedOne(t *testing.T) {
	data := base("widget.ports")
	data.Each = &check.Each{In: `["http"]`, As: "p", Key: "p"}
	data.When = `p == "http"`
	content := header + `subjects:
- {id: bad, type: widget, address: {id: bad, scope: {namespace: default}}, fired: {demo/widget.ports: [http]}}
expect:
- {subject: bad, check: demo/widget.ports, part: http, outcome: clear}
`
	got := run(t, map[string]string{"f.yaml": content}, data)
	says(t, "a wrong expectation", got, "got fire", "want clear")
}

// A declaration that differs in a later fixture is judged, whatever an earlier one declared.
func TestAdviceIsSaidForEveryDeclaration(t *testing.T) {
	data := failed()
	data.When = `self.facts.status == "failed" && self.facts.restarts != "3"`
	data.Tests = &check.Tests{Fires: []string{"a.yaml"}, Clears: []string{"a.yaml"}, Unknown: []string{"b.yaml"}}
	asText := strings.Replace(header, "{name: restarts, kind: number}", "{name: restarts, kind: string}", 1)
	// The first declaration has the fact as text, which draws no advice; the second as a number.
	got := run(t, map[string]string{
		"a.yaml": asText + subjects + `expect:
- {subject: bad, check: demo/widget.failed, outcome: unknown}
`,
		"b.yaml": header + subjects + expect,
	}, data)
	says(t, "the second declaration", got, "another kind")
}

func TestEvidenceNumbersAreComparedExactly(t *testing.T) {
	data := failed()
	data.Evidence = map[string]string{"status": "9007199254740993"}
	data.Message = ""
	content := header + subjects + strings.Replace(expect,
		"message: it is failed, evidence: {status: failed}", "evidence: {status: 9007199254740992}", 1)
	says(t, "a number", run(t, map[string]string{"f.yaml": content}, data), "evidence", "9007199254740993")
}

// An item with no value is expected by its reason.
func TestEvidenceWithNoValueIsExpectedByItsReason(t *testing.T) {
	data := failed()
	data.Message = ""
	sensitive := strings.Replace(subjects, "{id: bad, type: widget,", "{id: bad, sensitive: true, type: widget,", 1)
	content := header + sensitive + strings.Replace(expect,
		"message: it is failed, evidence: {status: failed}", "no_evidence: {status: forbidden}", 1)
	if got := run(t, map[string]string{"f.yaml": content}, data); len(got) != 0 {
		t.Error(got)
	}
	for name, wrong := range map[string]string{
		"another reason": "no_evidence: {status: invalid}",
		"no item":        "no_evidence: {other: forbidden}",
		"none expected":  "evidence: {}",
	} {
		other := strings.Replace(content, "no_evidence: {status: forbidden}", wrong, 1)
		says(t, name, run(t, map[string]string{"f.yaml": other}, data), "status")
	}
}

func TestLinksAreComparedByTheirParts(t *testing.T) {
	// A subject "slow one" and a check are not the subject "slow" and a check that begins with "one".
	renamed := strings.NewReplacer(
		"subject: slow, relation", `subject: "slow one", relation`,
		"{id: slow, type", `{id: "slow one", type`,
		"subject: slow, check: demo/widget.effect}]", `subject: slow, check: "one demo/widget.effect"}]`,
		"{subject: slow, check", `{subject: "slow one", check`,
	).Replace(linked)
	says(t, "ends", run(t, map[string]string{"f.yaml": header + renamed}, cause(), effect()), "links")
}

func TestAFixtureIsOneDocument(t *testing.T) {
	content := header + subjects + expect + "---\nexpect: []\n"
	says(t, "two documents", run(t, map[string]string{"f.yaml": content}, failed()), "f.yaml", "one document")
}

func TestAnExpectationThatContradictsItselfFails(t *testing.T) {
	for name, row := range map[string]struct {
		given string
		parts []string
	}{
		"both":                  {"evidence: {status: failed}, no_evidence: {status: forbidden}", []string{"status", "both"}},
		"a reason that is none": {"no_evidence: {status: gone}", []string{"no_evidence.status", "reason"}},
		"no reason":             {`no_evidence: {status: ""}`, []string{"no_evidence.status", "reason"}},
	} {
		content := header + subjects + strings.Replace(expect, "evidence: {status: failed}", row.given, 1)
		says(t, name, run(t, map[string]string{"f.yaml": content}, failed()), row.parts...)
	}
}

// related declares n bindings that only explains reads, under a prefix of its own.
func relatedCheck(name, prefix string, n int) check.Check {
	data := base(name)
	data.Class = "widget.cause"
	data.Bind = map[string]check.Binding{}
	for i := range n {
		data.Bind[prefix+strconv.Itoa(i)] = check.Binding{Related: &check.Related{
			Follow: []check.Hop{{Rel: "owns", Dir: check.DirectionIn}},
		}}
	}
	return data
}

// The limit of bindings is one check's: what two checks declare for one subject is not one finding's.
func TestAFindingHasTheBindingsOfItsOwnCheck(t *testing.T) {
	one, two := relatedCheck("widget.one", "a", 9), relatedCheck("widget.two", "b", 9)
	var given []string
	for i := range 9 {
		node := ": {related: [{subject: good, relation: owns, direction: in}]}"
		given = append(given, "a"+strconv.Itoa(i)+node, "b"+strconv.Itoa(i)+node)
	}
	content := header + `subjects:
- id: bad
  type: widget
  address: {id: bad, scope: {namespace: default}}
  facts: {status: failed}
  bindings: {` + strings.Join(given, ", ") + `}
- {id: good, type: widget, address: {id: good, scope: {namespace: default}}, facts: {status: ok}}
- {id: mute, type: widget, address: {id: mute, scope: {namespace: default}}, facts: {}}
expect:
- {subject: bad, check: demo/widget.one, outcome: fire}
- {subject: good, check: demo/widget.one, outcome: clear}
- {subject: mute, check: demo/widget.one, outcome: unknown}
- {subject: bad, check: demo/widget.two, outcome: fire}
- {subject: good, check: demo/widget.two, outcome: clear}
- {subject: mute, check: demo/widget.two, outcome: unknown}
`
	if got := run(t, map[string]string{"f.yaml": content}, one, two); len(got) != 0 {
		t.Error(got)
	}
}

// A fixture declares the facts of the checks it judges, not those of every check of its type.
func TestAFixtureJudgesOnlyItsChecks(t *testing.T) {
	other := base("widget.other")
	other.When = `self.facts.elsewhere == "x"`
	other.Tests = &check.Tests{Fires: []string{"g.yaml"}, Clears: []string{"g.yaml"}, Unknown: []string{"g.yaml"}}
	got := run(t, map[string]string{"f.yaml": header + subjects + expect}, failed(), other)
	for _, failure := range got {
		if strings.Contains(failure, "f.yaml") || strings.Contains(failure, "for the type") {
			t.Errorf("%q", failure)
		}
	}
	// One that the fixture expects is judged, and needs its facts.
	says(t, "an expected check", run(t, map[string]string{"f.yaml": header + subjects + expect +
		"- {subject: good, check: demo/widget.other, outcome: clear}\n"}, failed(), other), "elsewhere")
}

// That a finding has no link is held by judging what it could be linked to, named by the fixture or not.
func TestAnExpectationOfNoLinkIsJudged(t *testing.T) {
	subjectsOnly, _, _ := strings.Cut(linked, "expect:")
	content := header + subjectsOnly + `expect:
- {subject: bad, check: demo/widget.cause, outcome: fire, links: []}
- {subject: slow, check: demo/widget.cause, outcome: clear}
- {subject: mute, check: demo/widget.cause, outcome: unknown}
`
	content = strings.Replace(content, "facts: {status: slow}}",
		"facts: {status: slow}, bindings: {owners: {related: []}}}", 1)
	elsewhere := func(c *check.Check) {
		c.Tests = &check.Tests{Fires: []string{"g.yaml"}, Clears: []string{"g.yaml"}, Unknown: []string{"g.yaml"}}
	}

	target := effect()
	elsewhere(&target)
	says(t, "what explains names", run(t, map[string]string{"f.yaml": content}, cause(), target),
		"f.yaml", "links", "slow")

	// A duplicate is declared by either end.
	one := cause()
	one.Explains = nil
	other := effect()
	other.Class, other.SameAs = "other.effect", []string{"widget.cause"}
	other.When = `self.facts.status == "failed"`
	elsewhere(&other)
	says(t, "what names it as the same", run(t, map[string]string{"f.yaml": content}, one, other), "f.yaml", "links")

	lacking := effect()
	lacking.When = `self.facts.elsewhere == "x"`
	elsewhere(&lacking)
	says(t, "a target without its facts", run(t, map[string]string{"f.yaml": content}, cause(), lacking),
		"f.yaml", "links", lacking.ID, "elsewhere")

	// Without links nothing more is judged.
	for _, failure := range run(t, map[string]string{
		"f.yaml": strings.Replace(content, ", links: []", "", 1),
	}, cause(), lacking) {
		if strings.Contains(failure, "elsewhere") {
			t.Error(failure)
		}
	}
}

// A related object that is a subject of the fixture has the type and the name of that subject.
func TestARelatedSubjectGivesItsTypeAndName(t *testing.T) {
	data := cause()
	data.When = `self.facts.status == "failed" && owners[0].type == "widget" && owners[0].name == "slow"`
	content := header + strings.Replace(linked, "facts: {status: slow}}",
		"facts: {status: slow}, bindings: {owners: {related: []}}}", 1)
	if got := run(t, map[string]string{"f.yaml": content}, data, effect()); len(got) != 0 {
		t.Error(got)
	}
	for _, wrong := range []string{"name: other", "type: gadget"} {
		renamed := strings.Replace(content, "{subject: slow, relation", "{subject: slow, "+wrong+", relation", 1)
		says(t, wrong, run(t, map[string]string{"f.yaml": renamed}, data, effect()), "slow", strings.Split(wrong, ":")[0])
	}
}

// A fixture that no check names is one that its author thinks runs.
func TestAFixtureThatNoCheckNamesFails(t *testing.T) {
	whole := header + subjects + expect
	for name, file := range map[string]string{
		"beside the others":   "g.yaml",
		"in fixtures":         "fixtures/g.yml",
		"deeper in fixtures/": "fixtures/more/g.yaml",
	} {
		got := run(t, map[string]string{"f.yaml": whole, file: whole}, failed())
		wants(t, name, got, file, "no check names")
	}
	data := failed()
	data.Tests = &check.Tests{Fires: []string{"./f.yaml"}, Clears: []string{"f.yaml"}, Unknown: []string{"f.yaml"}}
	for _, failure := range run(t, map[string]string{"f.yaml": whole, "notes.md": "x"}, data) {
		if strings.Contains(failure, "no check names") {
			t.Error(failure)
		}
	}
}
