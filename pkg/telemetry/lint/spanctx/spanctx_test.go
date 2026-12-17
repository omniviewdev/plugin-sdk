package spanctx_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/linttest"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/spanctx"
)

func TestSpanctx(t *testing.T) {
	analysistest.Run(t, linttest.Testdata(t), spanctx.Analyzer, "spans")
}

func TestRoots(t *testing.T) {
	linttest.SetFlag(t, spanctx.Analyzer, "roots", "true")
	analysistest.Run(t, linttest.Testdata(t), spanctx.Analyzer, "roots")
}
