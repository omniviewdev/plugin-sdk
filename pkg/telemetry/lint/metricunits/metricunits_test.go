package metricunits_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/linttest"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/metricunits"
)

func TestMetricunits(t *testing.T) {
	linttest.SetFlag(t, metricunits.Analyzer, "registry", linttest.Registry(t, "test-registry.yaml"))
	analysistest.Run(t, linttest.Testdata(t), metricunits.Analyzer, "metrics", "metrics/inst", "metrics/user")
}
