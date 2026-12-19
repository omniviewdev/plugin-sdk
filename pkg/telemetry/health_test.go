package telemetry_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
)

func TestHealthLifecycle(t *testing.T) {
	h := telemetry.NewHealthTracker()
	assert.Equal(t, telemetry.ReadinessStarting, h.Snapshot().Readiness)
	h.SetReady()
	assert.Equal(t, telemetry.ReadinessReady, h.Snapshot().Readiness)

	h.Degrade(telemetry.HealthSyncBacklog, telemetry.HealthScopeConnection)
	h.Degrade(telemetry.HealthSyncBacklog, telemetry.HealthScopeConnection)
	h.Degrade(telemetry.HealthAuthFailed, telemetry.HealthScopePlugin)
	snap := h.Snapshot()
	assert.Equal(t, telemetry.ReadinessDegraded, snap.Readiness)
	assert.Equal(t, []telemetry.HealthReason{
		{Code: telemetry.HealthAuthFailed, Scope: telemetry.HealthScopePlugin, Count: 1},
		{Code: telemetry.HealthSyncBacklog, Scope: telemetry.HealthScopeConnection, Count: 2},
	}, snap.Reasons)

	h.Fail(telemetry.HealthConfigInvalid, telemetry.HealthScopePlugin)
	assert.Equal(t, telemetry.ReadinessFailing, h.Snapshot().Readiness)

	h.Recover(telemetry.HealthConfigInvalid, telemetry.HealthScopePlugin)
	assert.Equal(t, telemetry.ReadinessDegraded, h.Snapshot().Readiness)
	h.Recover(telemetry.HealthSyncBacklog, telemetry.HealthScopeConnection)
	h.Recover(telemetry.HealthAuthFailed, telemetry.HealthScopePlugin)
	snap = h.Snapshot()
	assert.Equal(t, telemetry.ReadinessReady, snap.Readiness)
	assert.Empty(t, snap.Reasons)
}

func TestHealthIgnoresInvalidReasons(t *testing.T) {
	h := telemetry.NewHealthTracker()
	h.SetReady()
	h.Degrade(telemetry.HealthCode(99), telemetry.HealthScopePlugin)
	h.Degrade(telemetry.HealthAuthFailed, telemetry.HealthScope(9))
	assert.Equal(t, telemetry.ReadinessReady, h.Snapshot().Readiness)
}

func TestHealthStartingStaysWithReasons(t *testing.T) {
	h := telemetry.NewHealthTracker()
	h.Degrade(telemetry.HealthDependencyMissing, telemetry.HealthScopePlugin)
	assert.Equal(t, telemetry.ReadinessDegraded, h.Snapshot().Readiness)
	h.Recover(telemetry.HealthDependencyMissing, telemetry.HealthScopePlugin)
	assert.Equal(t, telemetry.ReadinessStarting, h.Snapshot().Readiness)
}

func TestHealthConcurrent(t *testing.T) {
	h := telemetry.NewHealthTracker()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				h.Degrade(telemetry.HealthQueueOverflow, telemetry.HealthScopePlugin)
				_ = h.Snapshot()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, uint32(800), h.Snapshot().Reasons[0].Count)
}

func TestGoPanicDegradesHealth(t *testing.T) {
	telemetry.Health().Recover(telemetry.HealthPanicRecovered, telemetry.HealthScopePlugin)
	t.Cleanup(func() { telemetry.Health().Recover(telemetry.HealthPanicRecovered, telemetry.HealthScopePlugin) })
	done := make(chan struct{})
	telemetry.Go(context.Background(), "test.health-panic", func(context.Context) {
		defer close(done)
		panic("boom")
	})
	<-done
	assert.Eventually(t, func() bool {
		for _, r := range telemetry.Health().Snapshot().Reasons {
			if r.Code == telemetry.HealthPanicRecovered {
				return true
			}
		}
		return false
	}, 5e9, 1e6)
}
