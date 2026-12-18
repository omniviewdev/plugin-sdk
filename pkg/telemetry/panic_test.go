package telemetry_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdkdiag "github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
)

func panicsFor(op string) float64 {
	metrics, _ := sdkdiag.Default().Snapshot()
	total := 0.0
	for _, m := range metrics {
		if m.GetName() != "omniview.plugin.self.sdk.panics" {
			continue
		}
		for _, p := range m.GetPoints() {
			for _, a := range p.GetAttrs() {
				if a.GetValue() == op {
					total += p.GetValue()
				}
			}
		}
	}
	return total
}

func explode() { panic("canary-secret") }

func TestGoRecoversAndCounts(t *testing.T) {
	before := panicsFor("test_go_panic")
	done := make(chan struct{})
	telemetry.Go(context.Background(), "test.go-panic", func(context.Context) {
		defer close(done) // runs while the panic unwinds, before Go's recover
		explode()
	})
	<-done
	require.Eventually(t, func() bool { return panicsFor("test_go_panic") == before+1 },
		5*time.Second, time.Millisecond)
}

func TestGoNoPanicNoCount(t *testing.T) {
	before := panicsFor("test_go_ok")
	done := make(chan struct{})
	telemetry.Go(context.Background(), "test.go-ok", func(context.Context) { close(done) })
	<-done
	time.Sleep(10 * time.Millisecond)
	assert.InDelta(t, before, panicsFor("test_go_ok"), 0)
}

func TestSummarizePanicHasNoValue(t *testing.T) {
	var s telemetry.PanicSummary
	func() {
		defer func() { s = telemetry.SummarizePanic(recover()) }()
		explode()
	}()
	assert.Equal(t, "string", s.Type)
	require.NotEmpty(t, s.Frames)
	assert.Contains(t, s.Frames[0], "explode")
	assert.Len(t, s.Fingerprint, 16)
	assert.NotContains(t, s.Type+s.Fingerprint+s.Frames[0], "canary-secret")
}
