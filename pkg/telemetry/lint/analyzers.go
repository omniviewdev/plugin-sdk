// Package lint bundles the Omniview telemetry, privacy and performance analyzers.
//
// See README.md for the rules and plans/00-architecture-contract.md for the registry they enforce.
package lint

import (
	"golang.org/x/tools/go/analysis"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/hotpathalloc"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/logerr"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/metricunits"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/spanctx"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/telemetryattrs"
)

// Analyzers returns every analyzer in the suite.
func Analyzers() []*analysis.Analyzer {
	return []*analysis.Analyzer{
		telemetryattrs.Analyzer,
		spanctx.Analyzer,
		logerr.Analyzer,
		metricunits.Analyzer,
		hotpathalloc.Analyzer,
	}
}
