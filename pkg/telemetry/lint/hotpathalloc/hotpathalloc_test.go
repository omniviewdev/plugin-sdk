package hotpathalloc_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/hotpathalloc"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/linttest"
)

func TestHotpathalloc(t *testing.T) {
	analysistest.Run(t, linttest.Testdata(t), hotpathalloc.Analyzer, "hot")
}
