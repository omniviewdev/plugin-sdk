package telemetryattrs_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/linttest"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/telemetryattrs"
)

func TestWithRegistry(t *testing.T) {
	linttest.SetFlag(t, telemetryattrs.Analyzer, "registry", linttest.Registry(t, "test-registry.yaml"))
	analysistest.Run(t, linttest.Testdata(t), telemetryattrs.Analyzer, "attrs")
}

func TestWithoutRegistry(t *testing.T) {
	linttest.SetFlag(t, telemetryattrs.Analyzer, "registry", linttest.Registry(t, "no-such-registry.yaml"))
	analysistest.Run(t, linttest.Testdata(t), telemetryattrs.Analyzer, "attrsnoreg")
}
