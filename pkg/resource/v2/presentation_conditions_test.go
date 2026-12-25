package resourcev2_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Some types list conditions that are there while they hold and say no status. An author says so, so that a status
// member that was forgotten is still told.
func TestConditionsSayTheirStatusMemberOrThatThereIsNone(t *testing.T) {
	path := resourcev2.FieldPath{"status", "conditions"}
	without := resourcev2.ConditionsHint{Path: path, Type: "type", WithoutStatus: true}
	with := resourcev2.ConditionsHint{Path: path, Type: "type", Status: "status"}
	neither := resourcev2.ConditionsHint{Path: path, Type: "type"}
	both := resourcev2.ConditionsHint{Path: path, Type: "type", Status: "status", WithoutStatus: true}
	for name, row := range map[string]struct {
		hint    resourcev2.ConditionsHint
		refused bool
	}{"without": {without, false}, "with": {with, false}, "neither": {neither, true}, "both": {both, true}} {
		err := (&resourcev2.TypePresentation{ConditionsField: &row.hint}).Validate()
		assert.Equal(t, row.refused, err != nil, "%s: %v", name, err)
	}
}

func TestConditionsWithoutStatusKeepTheirMeaningThroughJSON(t *testing.T) {
	hint := resourcev2.ConditionsHint{
		Path: resourcev2.FieldPath{"status", "conditions"}, Type: "type", Message: "message", WithoutStatus: true,
	}
	encoded, err := json.Marshal(hint)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), `"status":`)

	var got resourcev2.ConditionsHint
	require.NoError(t, json.Unmarshal(encoded, &got))
	assert.Equal(t, hint, got)
	require.Error(t, json.Unmarshal([]byte(`{"path":["a"],"type":"t"}`), &got), "a forgotten status member")
}
