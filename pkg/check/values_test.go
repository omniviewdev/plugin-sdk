package check_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// The names an expression reads are the JSON names of these types, so the golden file pins every one of them. A change
// to it is a change to what every check that reads the binding means.
func TestTheValuesOfBindingsHaveTheShapesOfTheGolden(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	values := map[string]any{
		"related": []check.RelatedNode{{
			Type: "apps::v1::Deployment", Name: "web", Relation: "owns", Direction: check.DirectionIn,
			Facts: map[string]resourcev2.FactValue{
				"replicas": resourcev2.NumberFact(3),
				"paused":   resourcev2.BoolFact(false),
				"labels":   resourcev2.StringMapFact(map[string]string{"app": "web"}),
				"ports":    resourcev2.StringsFact([]string{"80", "443"}),
				"phase":    resourcev2.StringFact("Running"),
			},
		}},
		"historyChanges": []check.HistoryChange{{
			At: at, Before: json.RawMessage(`"512Mi"`), After: json.RawMessage(`"256Mi"`),
		}},
		"historyCount":    2,
		"historyVersions": []check.HistoryVersion{{At: at, Value: json.RawMessage(`null`)}},
		"metric":          check.MetricValue{Value: 0.75, At: at, Unit: "ratio"},
		"events": []check.EventValue{{
			At: at, Reason: "BackOff", Severity: severity.Warning, Message: "Back-off restarting failed container", Count: 4,
		}},
		"findings": []check.FindingValue{{
			Fingerprint: "0f0f", Check: "example/pod.crash-loop", Class: "workloads.restarts", Severity: severity.Error,
			Part: "web",
		}},
	}
	require.Equal(t, string(readTestdata(t, "values.json")), writeJSON(t, values))

	// What an engine wrote, a harness reads back.
	var related []check.RelatedNode
	data, err := json.Marshal(values["related"])
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &related))
	require.Equal(t, values["related"], related)
}

func TestTheClosedSetsOfBindingsAreClosed(t *testing.T) {
	for _, d := range []check.Direction{check.DirectionOut, check.DirectionIn} {
		require.True(t, d.Valid(), d)
	}
	for _, k := range []check.HistoryKind{check.HistoryChanges, check.HistoryCount, check.HistoryVersions} {
		require.True(t, k.Valid(), k)
	}
	require.Equal(t, []check.Aggregate{"current", "last", "min", "max", "avg", "rate"}, check.Aggregates())
	for _, a := range check.Aggregates() {
		require.True(t, a.Valid(), a)
	}
	for _, a := range []check.Automation{"", check.AutomationNever, check.AutomationEligible} {
		require.True(t, a.Valid(), a)
	}
	require.False(t, check.Direction("").Valid())
	require.False(t, check.Direction("up").Valid())
	require.False(t, check.HistoryKind("").Valid())
	require.False(t, check.Aggregate("").Valid())
	require.False(t, check.Aggregate("sum").Valid())
	require.False(t, check.Automation("always").Valid())
}
