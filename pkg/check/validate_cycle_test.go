package check_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// A schema built in Go can hold itself: it is refused, and Validate returns.
func TestAParamSchemaThatHoldsItselfIsRefused(t *testing.T) {
	cycle := action.SchemaProperty{Type: action.SchemaArray}
	cycle.Items = &cycle
	pack := validPack(t)
	pack.Checks[podCheck].Params["cycle"] = check.Param{Schema: cycle, Default: nil}
	require.Contains(t, fields(check.Validate(owner, pack)), "params.*.schema")
}
