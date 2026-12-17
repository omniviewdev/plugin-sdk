package logerr_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/linttest"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/logerr"
)

func TestLogerr(t *testing.T) {
	linttest.SetFlag(t, logerr.Analyzer, "registry", linttest.Registry(t, "test-registry.yaml"))
	analysistest.Run(t, linttest.Testdata(t), logerr.Analyzer, "logs")
}
