package signals_test

import (
	"regexp"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// FuzzSignalID checks the grammar of an id against the expression that states it, which is the oracle: an id is
// accepted exactly when the expression matches it and it is at most MaxNameBytes.
func FuzzSignalID(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed)
	}
	for _, tc := range idCases() {
		f.Add(tc.id)
	}
	grammar := regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
	f.Fuzz(func(t *testing.T, id string) {
		err := descriptorWith(func(d *signals.Descriptor) { d.ID = id }).Validate()
		want := len(id) <= signals.MaxNameBytes && grammar.MatchString(id)
		if !want {
			requireRule(t, err, signals.RuleFieldName)
			return
		}
		require.NoError(t, err)
		require.NoError(t, requestWith(func(r *signals.QueryRequest) { r.Signals = []string{id} }).Validate())
	})
}

func FuzzOpenRequest(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed, seed, int64(0), int64(0), 0)
	}
	f.Add("prod", "pod.logs", "api", "k", int64(testStart), int64(100), 20)
	f.Fuzz(func(t *testing.T, connection, signal, text, ref string, since, tail int64, limit int) {
		r := validOpen()
		r.Connection = connection
		r.Origin.Subject = clusterWide()
		r.Origin.Subject.Route.Connection = connection
		r.Signals = []string{signal}
		r.Since, r.Tail = since, tail
		r.Selection = signals.Selection{
			Rules:   []signals.SourceRule{{Text: text, Where: []signals.DimensionFilter{{Key: text, Values: []string{ref}}}}},
			Include: []string{ref},
			Exclude: []string{ref + "x"},
			Limit:   limit,
		}
		if err := r.Validate(); err != nil {
			requireKnownRefusal(t, err)
			return
		}
		require.True(t, utf8.ValidString(connection+signal+text+ref))
		require.NotEmpty(t, ref)
		require.GreaterOrEqual(t, since, int64(0))
		require.LessOrEqual(t, tail, int64(signals.MaxSafeInt))
		require.LessOrEqual(t, limit, signals.MaxSourceLimitCeiling)
	})
}

func FuzzSourcesRequest(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed, 0, 0)
	}
	f.Add("api", "namespace", "next", int(signals.MaxPageSize), 3)
	f.Fuzz(func(t *testing.T, text, key, cursor string, limit, state int) {
		r := signals.SourcesRequest{
			Text:   text,
			Where:  []signals.DimensionFilter{{Key: key, Values: []string{text}}},
			States: []signals.SourceState{signals.SourceStateFromCode(state)},
			Cursor: cursor,
			Limit:  limit,
		}
		if err := r.Validate(); err != nil {
			requireKnownRefusal(t, err)
			return
		}
		require.True(t, utf8.ValidString(text+key+cursor))
		require.NotEmpty(t, key)
		require.NotZero(t, r.States[0].Code(), "an accepted request names a state that is a word")
		require.LessOrEqual(t, limit, signals.MaxPageSize)
	})
}

func FuzzSessionEvent(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed, 0, 0)
	}
	f.Add("pod-1/app", "failed", "gone", 2, 5)
	f.Fuzz(func(t *testing.T, id, class, message string, kind, cause int) {
		event := signals.SessionEvent{
			Kind:     signals.SessionEventKindFromCode(kind),
			Source:   signals.SourceInfo{ID: id, State: signals.StateFailed, FailureCode: class, FailureMessage: message},
			SourceID: id,
			Summary:  signals.Summary{FailureClass: class},
			Cause:    signals.EndCauseFromCode(cause),
			Message:  message,
		}
		if err := event.Validate(); err != nil {
			requireKnownRefusal(t, err)
			return
		}
		require.NotZero(t, event.Kind.Code())
		require.True(t, utf8.ValidString(class) || event.Kind != signals.SessionSummary)
	})
}
