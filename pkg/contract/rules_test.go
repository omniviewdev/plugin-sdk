package contract_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The rules have one home: an id, a name, a severity on the one scale and a sentence, in the order of the plan. Rows
// exist for the rules of later phases so that their wording does not move; Check emits only the rows marked so.
func TestRulesHaveOneHome(t *testing.T) {
	rules := contract.Rules()
	ids := make([]string, len(rules))
	for i, rule := range rules {
		ids[i] = rule.ID
		require.NotEmpty(t, rule.Name, rule.ID)
		require.NotEmpty(t, rule.Sentence, rule.ID)
		require.Contains(t, []contract.Severity{contract.SeverityError, contract.SeverityWarning, contract.SeverityInfo},
			rule.Severity, rule.ID)
		found, ok := contract.LookupRule(rule.ID)
		require.True(t, ok)
		require.Equal(t, rule, found)
	}
	require.Equal(t, []string{
		"K001", "K002", "K003", "K004", "K005", "K006", "K007", "K008", "K009", "K010", "K011", "K012",
	}, ids)
	_, ok := contract.LookupRule("K999")
	require.False(t, ok)

	severity := map[string]contract.Severity{"K007": contract.SeverityInfo}
	emitted := map[string]bool{
		"K001": true, "K002": true, "K003": true, "K004": true, "K005": true, "K006": true, "K007": true, "K009": true,
		"K010": true,
	}
	for _, rule := range rules {
		want := contract.SeverityError
		if s, special := severity[rule.ID]; special {
			want = s
		}
		require.Equal(t, want, rule.Severity, rule.ID)
		require.Equal(t, emitted[rule.ID], rule.Emitted, rule.ID)
	}
	rule, _ := contract.LookupRule("K007")
	require.Equal(t, "Not verified for this Omniview version.", rule.Sentence)
	require.Equal(t, "facts-absent", rule.Name)
}

// The ids that are not K rows are the ones Check adds for what it cannot read, and have rows of their own.
func TestTheStageRulesAreTable(t *testing.T) {
	for _, id := range []string{
		contract.RuleFactsInvalid, contract.RuleIndexInvalid, contract.RuleDetailUnverifiable, contract.RuleTruncated,
		contract.RuleNoHost,
	} {
		rule, ok := contract.LookupRule(id)
		require.True(t, ok, id)
		require.True(t, rule.Emitted, id)
		require.Regexp(t, `^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`, id)
	}
	require.Equal(t, contract.SeverityInfo, mustRule(t, contract.RuleTruncated).Severity)
	require.Equal(t, contract.SeverityError, mustRule(t, contract.RuleFactsInvalid).Severity)
	// A defect of the checker's own index is not the plugin's: a warning, and the verdict is unverified.
	require.Equal(t, contract.SeverityWarning, mustRule(t, contract.RuleIndexInvalid).Severity)
	require.Equal(t, contract.SeverityInfo, mustRule(t, contract.RuleDetailUnverifiable).Severity)
}

func mustRule(t *testing.T, id string) contract.Rule {
	t.Helper()
	rule, ok := contract.LookupRule(id)
	require.True(t, ok, id)
	return rule
}

// K009 reports what the manifest loader refused: for a retired key, the key, its line and the loader's own sentence;
// for anything else a fixed sentence, since a schema message can quote the manifest.
func TestManifestFindings(t *testing.T) {
	findings := contract.ManifestFindings([]contract.ManifestProblem{
		{Key: "theme", Line: 4, Sentence: `plugin manifest key "theme" was removed; use accent`},
		{Sentence: "secret-token-123\x1b[31m\n"},
		{Key: "Not A Key\n", Line: -3, Sentence: "x"},
	})
	require.Len(t, findings, 3)
	require.Equal(t, contract.Finding{
		Stage: "manifest", Rule: "K009", Severity: contract.SeverityError, File: "plugin.yaml", Line: 4,
		Message: `plugin.yaml: theme: plugin manifest key "theme" was removed; use accent`,
	}, findings[0])
	for _, finding := range findings[1:] {
		require.Equal(t, "K009", finding.Rule)
		require.NotContains(t, finding.Message, "secret-token-123")
		require.NotContains(t, finding.Message, "\x1b")
		require.NotContains(t, finding.Message, "\n")
		require.NotContains(t, finding.Message, "Not A Key")
		require.Zero(t, finding.Line)
		require.Equal(t, "plugin.yaml", finding.File)
	}
	require.Equal(t, "plugin.yaml does not match the manifest schema.", findings[1].Message)
	require.Empty(t, contract.ManifestFindings(nil))

	many := make([]contract.ManifestProblem, 5*contract.MaxFindings)
	require.LessOrEqual(t, len(contract.ManifestFindings(many)), contract.MaxFindings)
}
