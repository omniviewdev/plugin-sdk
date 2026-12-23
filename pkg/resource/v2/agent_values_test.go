package resourcev2_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func TestHiddenFromAgents(t *testing.T) {
	sensitive := &resourcev2.HistoryPolicy{Sensitive: true}
	for name, tc := range map[string]struct {
		values  resourcev2.AgentValues
		history *resourcev2.HistoryPolicy
		hidden  bool
	}{
		"not said, no history policy":    {"", nil, false},
		"not said, not sensitive":        {"", &resourcev2.HistoryPolicy{}, false},
		"not said, sensitive":            {"", sensitive, true},
		"readable, though sensitive":     {resourcev2.AgentValuesReadable, sensitive, false},
		"hidden, though recorded":        {resourcev2.AgentValuesHidden, nil, true},
		"hidden and sensitive":           {resourcev2.AgentValuesHidden, sensitive, true},
		"a value this SDK does not know": {"sometimes", nil, true},
	} {
		got := resourcev2.ResourceType{AgentValues: tc.values, History: tc.history}.HiddenFromAgents()
		assert.Equal(t, tc.hidden, got, name)
	}
}

// What history records of a type does not change with what agents may read.
func TestAgentValuesLeavesHistoryAlone(t *testing.T) {
	declared := resourcev2.ResourceType{
		AgentValues: resourcev2.AgentValuesReadable,
		History:     &resourcev2.HistoryPolicy{Sensitive: true},
		Facts: []resourcev2.FactField{
			{Name: "chart", Kind: resourcev2.FactKindString, Track: resourcev2.FactTrackChanges},
		},
	}
	assert.Equal(t, resourcev2.FactTrackNone, declared.FactTracking("chart"))
	declared.AgentValues, declared.History = resourcev2.AgentValuesHidden, nil
	assert.Equal(t, resourcev2.FactTrackChanges, declared.FactTracking("chart"))
}

func TestAgentValuesJSON(t *testing.T) {
	declared := resourcev2.ResourceType{
		Type: "acme:widgets", IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
		Representations: []resourcev2.Representation{{ID: "document", Revision: "rep-1"}},
		Capabilities:    []resourcev2.Capability{},
		AgentValues:     resourcev2.AgentValuesHidden,
	}
	out, err := json.Marshal(declared)
	require.NoError(t, err)
	assert.Contains(t, string(out), `"agentValues":"hidden"`)
	var read resourcev2.ResourceType
	require.NoError(t, json.Unmarshal(out, &read))
	assert.Equal(t, resourcev2.AgentValuesHidden, read.AgentValues)
	unknown := strings.Replace(string(out), `"hidden"`, `"sometimes"`, 1)
	require.Error(t, json.Unmarshal([]byte(unknown), &read), "an unknown value")

	declared.AgentValues = resourcev2.AgentValuesUnset
	out, err = json.Marshal(declared)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "agentValues", "not said is not sent")
}
