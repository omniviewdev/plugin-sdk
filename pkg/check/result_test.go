package check_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// The strings are written to findings, tool output and transitions, and other layers map their own statuses onto them,
// so a spelling is a contract.
func TestOutcomesAndReasonsHaveStableStrings(t *testing.T) {
	for _, tc := range []struct {
		outcome check.Outcome
		text    string
	}{
		{check.OutcomeFire, "fire"},
		{check.OutcomeClear, "clear"},
		{check.OutcomeUnknown, "unknown"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			require.Equal(t, tc.text, string(tc.outcome))
			require.True(t, tc.outcome.Valid())
			require.True(t, check.Outcome(tc.text).Valid())
		})
	}
	for _, tc := range []struct {
		reason check.Reason
		text   string
	}{
		{check.ReasonMissing, "missing"},
		{check.ReasonForbidden, "forbidden"},
		{check.ReasonOverBudget, "over-budget"},
		{check.ReasonUnavailable, "unavailable"},
		{check.ReasonInvalid, "invalid"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			require.Equal(t, tc.text, string(tc.reason))
			require.True(t, tc.reason.Valid())
			require.True(t, check.Reason(tc.text).Valid())
		})
	}
}

func TestReasonsListsTheFiveReasonsInOrder(t *testing.T) {
	require.Equal(t, []check.Reason{
		check.ReasonMissing, check.ReasonForbidden, check.ReasonOverBudget, check.ReasonUnavailable, check.ReasonInvalid,
	}, check.Reasons())

	// A caller may keep and change what Reasons returns, so the next caller must not see the change.
	reasons := check.Reasons()
	reasons[0] = ""
	require.Equal(t, check.ReasonMissing, check.Reasons()[0])
}

// An outcome or a reason that is spelled another way is not one: nothing maps it, and nothing guesses it.
func TestOtherTextIsNeitherAnOutcomeNorAReason(t *testing.T) {
	for _, text := range []string{
		"", " ", "Fire", "FIRE", "fire ", "fired", "ok", "healthy", "pass", "fail", "resolved", "firing",
		"over_budget", "overbudget", "Over-Budget", "denied", "not-found", "deadline", "error", "1",
	} {
		require.False(t, check.Outcome(text).Valid(), "outcome %q", text)
	}
	for _, text := range []string{
		"", " ", "Missing", "missing ", "absent", "denied", "over_budget", "overbudget", "budget", "not-available",
		"unavailable\n", "fire", "unknown", "ok", "healthy",
	} {
		require.False(t, check.Reason(text).Valid(), "reason %q", text)
	}
}

// The result is plain data and has no CEL. Its JSON is what a tool, a fixture or another process reads.
func TestResultIsJSON(t *testing.T) {
	fired := check.Result{
		Outcome: check.OutcomeFire,
		Message: "app restarted 7 times",
		Evidence: []check.EvidenceItem{
			{Name: "count", Value: json.RawMessage(`7`)},
			{Name: "image", Value: json.RawMessage(`"app:1"`)},
			{Name: "log", Reason: check.ReasonOverBudget},
		},
		Cost: 42,
	}
	data, err := json.Marshal(fired)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"outcome": "fire",
		"message": "app restarted 7 times",
		"evidence": [
			{"name": "count", "value": 7},
			{"name": "image", "value": "app:1"},
			{"name": "log", "reason": "over-budget"}
		],
		"cost": 42
	}`, string(data))
	var decoded check.Result
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, fired, decoded)

	unknown := check.Result{Outcome: check.OutcomeUnknown, Reason: check.ReasonMissing, Detail: "fact statusRole"}
	data, err = json.Marshal(unknown)
	require.NoError(t, err)
	require.JSONEq(t, `{"outcome": "unknown", "reason": "missing", "detail": "fact statusRole"}`, string(data))

	data, err = json.Marshal(check.Result{Outcome: check.OutcomeClear})
	require.NoError(t, err)
	require.JSONEq(t, `{"outcome": "clear"}`, string(data))
}
