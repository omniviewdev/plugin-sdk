package action_test

import (
	"encoding/json"
	"errors"
	"strings"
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
		{action.EventAffected, "", false},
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

func TestEventJSONPreservesCallerDecoding(t *testing.T) {
	t.Run("use number", func(t *testing.T) {
		decoder := json.NewDecoder(strings.NewReader(`{"type":"complete","data":9007199254740993}`))
		decoder.UseNumber()
		var event action.Event[any, struct{}, struct{}]
		require.NoError(t, decoder.Decode(&event))
		require.NotNil(t, event.Data)
		require.Equal(t, json.Number("9007199254740993"), *event.Data)
	})
	t.Run("disallow unknown fields", func(t *testing.T) {
		type result struct {
			Accepted int `json:"accepted"`
		}
		decoder := json.NewDecoder(strings.NewReader(`{"type":"complete","data":{"accepted":2,"extra":true}}`))
		decoder.DisallowUnknownFields()
		var event action.Event[result, struct{}, struct{}]
		require.ErrorContains(t, decoder.Decode(&event), `unknown field "extra"`)
	})
	t.Run("nullable data", func(t *testing.T) {
		var data map[string]string
		event := action.Event[map[string]string, struct{}, struct{}]{Type: action.EventComplete, Data: &data}
		raw, err := json.Marshal(event)
		require.NoError(t, err)
		require.Equal(t, `{"type":"complete","data":null}`, string(raw))
		require.NoError(t, json.Unmarshal(raw, &event))
		require.Nil(t, event.Data)
	})
	t.Run("opaque data", func(t *testing.T) {
		var event action.Event[json.RawMessage, struct{}, struct{}]
		require.NoError(t, json.Unmarshal([]byte(`{"type":"complete","data":1e4097}`), &event))
		require.NotNil(t, event.Data)
		require.Equal(t, json.RawMessage("1e4097"), *event.Data)
	})
}

type eventJSONProbe func() ([]byte, error)

func (p eventJSONProbe) MarshalJSON() ([]byte, error) { return p() }

func TestEventJSONReportsDataCycles(t *testing.T) {
	event := action.Event[any, struct{}, struct{}]{Type: action.EventProgress}
	calls := 0
	var data any = []any{eventJSONProbe(func() ([]byte, error) {
		// Stop runaway recursion if a regression bypasses the encoder's cycle check.
		calls++
		if calls > 4096 {
			return nil, errors.New("event cycle was not detected")
		}
		return []byte(`true`), nil
	}), &event}
	event.Data = &data
	_, err := json.Marshal(&event)
	var cycle *json.UnsupportedValueError
	if !errors.As(err, &cycle) {
		t.Fatal("marshal did not report an event data cycle")
	}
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
			action.Event[result, publicError, progress]{
				Type: action.EventAffected,
				Affected: &action.AffectedFrame{
					Sequence: 1,
					Resources: []action.AffectedResource{{
						Type: "pods", Scope: []action.AffectedScope{}, ID: "pod", Incarnation: "uid",
						Disposition: action.DispositionAccepted,
					}},
				},
			},
			`{"type":"affected","affected":` + affectedFrameJSON + `}`,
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
