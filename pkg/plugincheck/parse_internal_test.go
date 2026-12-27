//go:build unix

package plugincheck

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The files of testdata are what the programs wrote for real, with the plugin's folder written as /plugin.
func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(data)
}

func places(findings []contract.Finding) []string {
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, fmt.Sprintf("%s %s:%d %s", f.Rule, f.File, f.Line, f.Message))
	}
	return out
}

func parsed(t *testing.T, parse func(c *checker, output string) int, name string) []string {
	t.Helper()
	c := &checker{dir: "/plugin"}
	require.Empty(t, c.findings)
	n := parse(c, fixture(t, name))
	require.Len(t, c.findings, n)
	return places(c.findings)
}

func TestTypeErrorsAreReadWithTheirPlace(t *testing.T) {
	got := parsed(t, (*checker).typeErrors, "tsc.txt")
	require.Len(t, got, 1)
	require.True(t, strings.HasPrefix(got[0], "ui.type ui/src/page.tsx:8 TS2322: Property 'titel' does not exist"), got[0])
	require.True(t, strings.HasSuffix(got[0], "Did you mean 'title'?"), "what to do is at the end: "+got[0])
}

func TestAFailedTestIsReadWithItsPlaceAndItsMessage(t *testing.T) {
	require.Equal(t, []string{
		"ui.test ui/src/entry.test.ts:14 the host admits the contribution: " +
			"AssertionError: expected [ Array(1) ] to deeply equal []",
	}, parsed(t, (*checker).testErrors, "vitest.txt"))
}

// A workspace of several projects puts the project before the file.
func TestAFailedTestOfAProjectIsRead(t *testing.T) {
	c := &checker{dir: "/plugin"}
	require.Equal(t, 1, c.testErrors(strings.Replace(fixture(t, "vitest.txt"), " FAIL  src/", " FAIL  |node| src/", 1)))
	require.Equal(t, "ui/src/entry.test.ts", c.findings[0].File)
	require.Equal(t, 14, c.findings[0].Line)
}

func TestABuildErrorIsReadOnceWithItsPlace(t *testing.T) {
	require.Equal(t, []string{
		"ui.type ui/src/broken.ts:1 TS2307: Cannot find module './nowhere.js' or its corresponding type declarations.",
	}, parsed(t, (*checker).buildErrors, "vite.txt"))
	require.Equal(t, []string{"ui.type ui/src/broken.ts:2 TS1005: ']' expected."},
		parsed(t, (*checker).buildErrors, "vite-syntax.txt"))
}

func TestCompilerAndVetLinesAreRead(t *testing.T) {
	compiler := func(c *checker, output string) int { return c.compilerFindings(RuleGoBuild, output) }
	require.Equal(t, []string{"go.build pkg/main.go:4 undefined: undefined"}, parsed(t, compiler, "go-build.txt"))
	require.Equal(t, []string{`go.build pkg/main.go:6 fmt.Printf format %d has arg "x" of wrong type string`},
		parsed(t, compiler, "go-vet.txt"))
}

// Only the innermost failed test is named, a panic has the place of the test, and no package is named twice.
func TestGoTestsAreReadFromTheirEvents(t *testing.T) {
	folders := map[string]string{"example.com/fx/internal/x": "internal/x", "example.com/fx/pkg": "pkg"}
	tests := func(c *checker, output string) int { return c.testFindings(result{stdout: output}, folders) }
	require.Equal(t, []string{
		"go.test internal/x/x_test.go:7 TestA/sub_one: got 1, want 2",
		"go.test internal/x/x_test.go:12 TestB: panic: boom [recovered, repanicked]",
	}, parsed(t, tests, "go-test.json"))
	require.Equal(t, []string{"go.test internal/x/x_test.go:5 undefined: nothing"},
		parsed(t, tests, "go-test-build.json"))
}

// A t.Log before the failure is not its reason, and a failure that says nothing on its first line says it below.
func TestTheReasonOfAFailedTestIsWhatItReportedAsAnError(t *testing.T) {
	folders := map[string]string{"example.com/fx/internal/x": "internal/x"}
	tests := func(c *checker, output string) int { return c.testFindings(result{stdout: output}, folders) }
	require.Equal(t, []string{
		"go.test internal/x/base_test.go:16 TestLog: REAL REASON",
		"go.test internal/x/base_test.go:20 TestSum: Error: Not equal: expected: 2 actual : 3 Messages: sums",
	}, parsed(t, tests, "go-test-reasons.json"))
}

// Go before 1.27 does not mark which lines are errors: then all that the test said is shown, and nothing is picked as
// the reason.
func TestWithNoMarkOfErrorsNothingIsPickedAsTheReason(t *testing.T) {
	marks := regexp.MustCompile(`,"OutputType":"[a-z-]+"`)
	c := &checker{dir: "/plugin"}
	old := marks.ReplaceAllString(fixture(t, "go-test-reasons.json"), "")
	require.Equal(t, 2, c.testFindings(result{stdout: old}, map[string]string{"example.com/fx/internal/x": "internal/x"}))
	got := places(c.findings)
	require.Equal(t, "go.test internal/x/base_test.go:16 TestLog: base_test.go:15: harmless note\n"+
		"base_test.go:16: REAL REASON", got[0])
	require.Contains(t, got[1], "go.test internal/x/base_test.go:20 TestSum: ")
	require.Contains(t, got[1], "expected: 2")
}

func TestAMessageCannotDriveATerminalOrARunner(t *testing.T) {
	got := clean("\x1b[31mred\x1b[0m\x1b]8;;http://x\x07link\x07\r\n::error::x\n  ::set-output a\nsee ##[error]y\tz\x00")
	require.Equal(t, "redlink\n: :error::x\n: :set-output a\nsee ## [error]y z", got)
	long := clean(strings.Repeat("a", 2000) + " Did you mean 'title'?")
	require.Less(t, len([]rune(long)), 600)
	require.True(t, strings.HasSuffix(long, "Did you mean 'title'?"))
	// Azure and TeamCity read their commands anywhere in a line.
	require.Equal(t, "## vso[task.x] ## teamcity[y] ## [z]", clean("##vso[task.x] ##teamcity[y] ##[z]"))
	// A value that is printed in a line of its own cannot make a second one.
	require.Equal(t, "1 pass · 0 errors", oneLine("1\npass · 0 errors"))
}

func TestOrderPutsErrorsFirstDropsRepeatsAndStaysShort(t *testing.T) {
	warning := finding(StageManifest, RuleManifest, contract.SeverityWarning, "a", 1, "w")
	failure := finding(StageUI, RuleUIType, contract.SeverityError, "b", 2, "e")
	require.Equal(t, []contract.Finding{failure, warning},
		order([]contract.Finding{warning, failure, failure, warning}, false))
	var many []contract.Finding
	for i := range 250 {
		many = append(many, finding(StageUI, RuleUIType, contract.SeverityError, "a", i+1, "e"))
	}
	kept := order(many, false)
	require.Len(t, kept, maxFindings)
	require.Equal(t, contract.RuleTruncated, kept[maxFindings-1].Rule)
	require.Contains(t, kept[maxFindings-1].Message, "151 more")
}

// A finding with no hint says what is wrong and not what to do.
func TestEveryRuleHasAHint(t *testing.T) {
	rules := []string{
		RuleManifest, RuleEntry, RuleGoReplace, RuleUIVersions, RuleUILock, RuleVersionMismatch, RuleGoBuild, RuleGoVet,
		RuleGoTest, RuleUIType, RuleUITest, RuleUIBuild, RuleNoAdmission, RuleArchive, RuleChanged, RuleMissing,
		RuleRepository, RuleReadme, RuleLicence, RuleIcon, RulePlaceholder, RuleNoBackend, contract.RuleFactsInvalid,
		contract.RuleIndexInvalid, contract.RuleDetailUnverifiable, contract.RuleTruncated,
	}
	for _, rule := range contract.Rules() {
		rules = append(rules, rule.ID)
	}
	for _, rule := range rules {
		require.NotEmpty(t, hintOf(rule), rule)
	}
}

// Nothing is a pass that was not compared in full.
func TestTheVerdictPassesOnlyWhatWasCompared(t *testing.T) {
	full := Report{Targets: []Target{{Fit: contract.FitFits, NotCompared: []string{}}}}
	require.Equal(t, contract.VerifyPass, verdict(full, false))
	require.Equal(t, contract.VerifyUnverified, verdict(full, true))
	require.Equal(t, contract.VerifyUnverified, verdict(Report{}, false))
	for _, target := range []Target{
		{Fit: contract.FitFits, NotCompared: []string{"sdk/manifest@1"}},
		{Fit: contract.FitUnknown}, {Fit: contract.FitTooNew}, {Fit: contract.FitTooOld}, {Fit: contract.FitMissing},
	} {
		require.Equal(t, contract.VerifyUnverified, verdict(Report{Targets: []Target{target}}, false), target.Fit)
	}
	skipped := full
	skipped.NotCompared = []string{"actions (the plugin's SDK does not list them)"}
	require.Equal(t, contract.VerifyUnverified, verdict(skipped, false))
	blocked := full
	blocked.Stages = []Stage{{Stage: StageGo, State: StateNotRun, blocked: true}}
	require.Equal(t, contract.VerifyUnverified, verdict(blocked, false))
	blocked.Findings = []contract.Finding{{Severity: contract.SeverityError}}
	require.Equal(t, contract.VerifyFail, verdict(blocked, false))
}
