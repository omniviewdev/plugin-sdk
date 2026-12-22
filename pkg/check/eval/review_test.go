package eval_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
)

// placeholders is a message of count placeholders, each the path that format makes of its number.
func placeholders(count int, format string) string {
	var message strings.Builder
	for i := range count {
		message.WriteByte('{')
		fmt.Fprintf(&message, format, i)
		message.WriteByte('}')
	}
	return message.String()
}

func TestProblemsOfACheckForATypeAreBounded(t *testing.T) {
	const count = 1000
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.Message = placeholders(count, "self.body.a%d.b")
	lib, _ := eval.Compile(owner, pack(data))
	compiled, ok := lib.Check(data.ID)
	if !ok {
		t.Fatal("a long message refused the check")
	}
	_, issues := compiled.Program(body("numbers", cel.IntType))
	want := fmt.Sprintf("and %d more", count-check.MaxIssues)
	if len(issues) != check.MaxIssues+1 || issues[check.MaxIssues].Message != want {
		t.Fatalf("%d issues, the last %v, want %q", len(issues), issues[len(issues)-1], want)
	}
}

func TestCompileCountsTheProblemsItLeavesOut(t *testing.T) {
	const count = 200
	data := widgetCheck()
	data.Message = placeholders(count, "self.nope%d")
	_, issues := eval.Compile(owner, pack(data))
	// The length of the message is one more problem, which comes before those of its placeholders.
	want := fmt.Sprintf("and %d more", count+1-check.MaxIssues)
	if len(issues) != check.MaxIssues+1 || issues[check.MaxIssues].Message != want || issues[check.MaxIssues].AuthorOnly {
		t.Fatalf("%d issues, the last %+v, want %q", len(issues), issues[len(issues)-1], want)
	}
}

func TestARepeatedProblemIsReportedOnce(t *testing.T) {
	data := widgetCheck()
	data.Message = strings.Repeat("{self.nope}", 1000)
	_, issues := eval.Compile(owner, pack(data))
	if len(issues) != 2 {
		t.Fatalf("%d issues: %v ...", len(issues), issues[:min(3, len(issues))])
	}
}

func TestIssuesOfACheckComeInFieldOrder(t *testing.T) {
	data := widgetCheck()
	data.Message = strings.Repeat("m", check.MaxMessageBytes+1)
	data.When = "self.facts.status =="
	_, issues := eval.Compile(owner, pack(data))
	if len(issues) != 2 || issues[0].Field != "when" || issues[1].Field != "message" {
		t.Fatalf("issues = %v", issues)
	}
}

func TestSelfIsReadOnlyByItsMembers(t *testing.T) {
	for _, when := range []string{
		`[self].exists(s, s.facts.status == "failed")`,
		`dyn(self).body.x == 1`,
		`dyn(.self).body.x == 1`,
		`.self.body.x == 1`,
		`self["body"] == 1`,
		`[self.facts.a, self].size() > 0`,
		`type(self) == type(self)`,
		`{"s": self}.s.facts.status == "failed"`,
	} {
		data := widgetCheck()
		data.When = when
		lib, issues := eval.Compile(owner, pack(data))
		if len(lib.Checks()) != 0 || len(issues) == 0 || issues[0].Field != "when" {
			t.Errorf("%s is admitted: issues = %v", when, issues)
		}
	}
}

func TestAnIntegerDefaultOutOfRangeIsRefused(t *testing.T) {
	param := func(value string) check.Param {
		return check.Param{Schema: action.SchemaProperty{Type: action.SchemaInteger}, Default: json.RawMessage(value)}
	}
	for _, value := range []string{"9223372036854775808", "1e19", "9223372036854775808.0"} {
		data := widgetCheck()
		data.Params = map[string]check.Param{"limit": param(value)}
		lib, issues := eval.Compile(owner, pack(data))
		if len(lib.Checks()) != 0 {
			t.Errorf("%s is admitted: %v", value, issues)
		}
	}
}

// The elements of an array param that declares no items are typed by no schema: one that no int64 holds is a
// double, and the check loads.
func TestAnUntypedNumberOutOfIntegerRangeLoads(t *testing.T) {
	data := widgetCheck()
	data.Params = map[string]check.Param{
		"samples": {Schema: action.SchemaProperty{Type: action.SchemaArray}, Default: json.RawMessage("[1e300]")},
	}
	data.When = `params.samples.size() == 1`
	compileOne(t, data)
}

func TestExpressionBounds(t *testing.T) {
	for text, when := range map[string]string{
		"is longer than":     `"` + strings.Repeat("a", celprofile.MaxSourceBytes) + `" == ""`,
		"exceeds node limit": `[` + strings.Repeat("1,", celprofile.MaxNodes) + `1].size() > 0`,
	} {
		data := widgetCheck()
		data.When = when
		lib, issues := eval.Compile(owner, pack(data))
		if len(lib.Checks()) != 0 || len(issues) != 1 || !strings.Contains(issues[0].Message, text) {
			t.Errorf("%s: issues = %v", text, issues)
		}
	}
}
