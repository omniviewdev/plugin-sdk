package eval_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

const owner = "demo"

func widgetCheck() check.Check {
	return check.Check{
		ID:       owner + "/widget.failed",
		Version:  "1.0.0",
		Title:    "Widget has failed",
		Category: check.CategoryReliability,
		Severity: severity.Warning,
		Maturity: check.MaturityStable,
		Target:   check.Target{Provider: owner, Type: "widget"},
		When:     `self.facts.status == "failed"`,
	}
}

func pack(checks ...check.Check) check.Pack {
	return check.Pack{Schema: check.PackSchema, Checks: checks}
}

func TestCompileReturnsStaticAndCELProblemsInOrder(t *testing.T) {
	static, broken := widgetCheck(), widgetCheck()
	static.Severity = severity.Debug
	broken.ID = owner + "/widget.broken"
	broken.When = "self.facts.status =="

	lib, issues := eval.Compile(owner, pack(static, broken))
	if len(lib.Checks()) != 0 {
		t.Fatalf("a refused check is in the library: %d checks", len(lib.Checks()))
	}
	if len(issues) != 2 || issues[0].Check != static.ID || issues[0].Field != "severity" ||
		issues[1].Check != broken.ID || issues[1].Field != "when" {
		t.Fatalf(
			"issues = %v, want the severity of %s and then the predicate of %s",
			issues,
			static.ID,
			broken.ID,
		)
	}
	// The order is that of the checks in the pack, not of the stage that found the problem.
	_, issues = eval.Compile(owner, pack(broken, static))
	if len(issues) != 2 || issues[0].Field != "when" || issues[1].Field != "severity" {
		t.Fatalf("issues = %v, want the predicate and then the severity", issues)
	}
}
