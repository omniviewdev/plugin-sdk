package checktest_test

import (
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
