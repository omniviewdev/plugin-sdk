package resourcev2_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Some types list conditions that are present or not and say no status: a list of what is wrong, each with its type and its message.
func TestConditionsMayHaveNoStatusMember(t *testing.T) {
	hint := &resourcev2.ConditionsHint{Path: resourcev2.FieldPath{"status", "conditions"}, Type: "type", Message: "message"}
	require.NoError(t, (&resourcev2.TypePresentation{ConditionsField: hint}).Validate())

	hint.Type = ""
	require.Error(t, (&resourcev2.TypePresentation{ConditionsField: hint}).Validate())
}
