package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
)

// The caps of a session that logs v2 has are logs v2's, which the comments of the caps name. This test is the only
// place that this package's files name logs v2, and it goes when logs v2 does. logs v2's flowBudget and
// streamOutputBuffer are not exported, so FlowBudgetBytes (4 MiB) and OutputBuffer (4) have no row here.
func TestTheStreamCapsEqualLogsV2s(t *testing.T) {
	for name, pair := range map[string][2]int64{
		"MaxBatchRows":          {signals.MaxBatchRows, logsv2.MaxBatchLines},
		"MaxBatchBytes":         {signals.MaxBatchBytes, logsv2.MaxBatchBytes},
		"BatchDelay":            {int64(signals.BatchDelay), int64(logsv2.BatchDelay)},
		"DefaultSourceLimit":    {signals.DefaultSourceLimit, logsv2.DefaultLimit},
		"SourceLimitCeiling":    {signals.SourceLimitCeiling, logsv2.SDKLimitCeiling},
		"MaxSourceLimitCeiling": {signals.MaxSourceLimitCeiling, logsv2.MaxLimitCeiling},
		"MaxRemovedSources":     {signals.MaxRemovedSources, logsv2.MaxRemovedEntries},
		"MaxSelectionRefs":      {signals.MaxSelectionRefs, logsv2.MaxSelectionRefs},
		"MaxSourceKindBytes":    {signals.MaxSourceKindBytes, logsv2.MaxSourceKindBytes},
		"MaxSourceLabelBytes":   {signals.MaxSourceLabelBytes, logsv2.MaxSourceLabelBytes},
		"DefaultPageSize":       {signals.DefaultPageSize, logsv2.DefaultPageSize},
		"MaxPageSize":           {signals.MaxPageSize, logsv2.MaxPageSize},
		"MaxFacetValues":        {signals.MaxFacetValues, logsv2.MaxFacetValues},
	} {
		require.Equal(t, pair[1], pair[0], name)
	}
}
