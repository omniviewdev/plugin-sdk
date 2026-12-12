package action_test

import (
	"encoding/json"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

func TestEventOutcome(t *testing.T) {
	for _, tc := range []struct {
		typeOf   action.EventType
		outcome  action.Outcome
		terminal bool
	}{
		{action.EventReady, "", false},
		{action.EventProgress, "", false},
		{action.EventComplete, "succeeded", true},
		{action.EventError, "failed", true},
		{action.EventCancelled, "cancelled", true},
		{action.EventUnknown, "unknown", true},
		{"", "", false},
		{"output", "", false},
		{"denied", "", false},
	} {
		got, terminal := tc.typeOf.Outcome()
		require.Equal(t, tc.terminal, terminal, string(tc.typeOf))
		require.Equal(t, tc.outcome, got, string(tc.typeOf))
	}
	require.Equal(t, action.Outcome("denied"), action.OutcomeDenied)
}

func TestEventWireGolden(t *testing.T) {
	type result struct {
		Accepted uint64 `json:"accepted"`
	}
	type publicError struct {
		Code string `json:"code"`
	}
	type progress struct {
		Label string `json:"label"`
	}
	for _, tc := range []struct {
		event action.Event[result, publicError, progress]
		wire  string
	}{
		{action.Event[result, publicError, progress]{Type: action.EventReady}, `{"type":"ready"}`},
		{
			action.Event[result, publicError, progress]{Type: action.EventProgress, Data: &result{Accepted: 2}, Activity: &progress{Label: "Accepted"}},
			`{"type":"progress","data":{"accepted":2},"activity":{"label":"Accepted"}}`,
		},
		{
			action.Event[result, publicError, progress]{Type: action.EventComplete, Data: &result{Accepted: 9007199254740993}},
			`{"type":"complete","data":{"accepted":9007199254740993}}`,
		},
		{
			action.Event[result, publicError, progress]{Type: action.EventError, Error: &publicError{Code: "CONFLICT"}},
			`{"type":"error","error":{"code":"CONFLICT"}}`,
		},
		{action.Event[result, publicError, progress]{Type: action.EventCancelled}, `{"type":"cancelled"}`},
		{action.Event[result, publicError, progress]{Type: action.EventUnknown}, `{"type":"unknown"}`},
	} {
		t.Run(string(tc.event.Type), func(t *testing.T) {
			encoded, err := json.Marshal(tc.event)
			require.NoError(t, err)
			require.Equal(t, tc.wire, string(encoded))
			var decoded action.Event[result, publicError, progress]
			require.NoError(t, json.Unmarshal([]byte(tc.wire), &decoded))
			require.Equal(t, tc.event, decoded)
		})
	}
}
