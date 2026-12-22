package logs

import (
	"context"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// A session can be closed, paused or resumed as soon as it is published. The reply to its
// creation is of the session as it was admitted all the same.
func TestCreatedSessionIsReportedAsAdmittedWhenItIsClosedBeforeTheReply(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := NewManager(ManagerConfig{Clock: clock})
	defer m.Close()
	closed := make(chan error, 1)
	m.hookPublished = func(sessionID string) {
		go func() { closed <- m.CloseSession(nil, sessionID) }()
		// CloseSession starts its timeout once the session is closed, and waits there for
		// the orchestration, which has not started.
		if err := clock.WaitForTimers(t.Context(), 1); err != nil {
			t.Error(err)
		}
	}

	session, err := m.CreateResourceSession(
		types.NewPluginContext(t.Context(), "test", nil, nil, nil),
		CreateSessionOptions{
			ResourceKey:  "container-1",
			ResourceID:   "test-resource",
			ResourceData: &resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != LogSessionStatusConnecting {
		t.Errorf("initial status = %d, want CONNECTING (%d)", session.Status, LogSessionStatusConnecting)
	}
	if err = <-closed; err != nil {
		t.Fatal(err)
	}
}

func TestReadinessCounterBeyondInt32(t *testing.T) {
	const sourceCount = int64(1<<31) + 1
	ss := &sessionState{
		session:          LogSession{ID: "large-session", Status: LogSessionStatusInitializing},
		ctx:              context.Background(),
		totalSources:     sourceCount,
		initialSourceIDs: map[string]struct{}{"last-source": {}},
	}
	ss.readySources.Store(sourceCount - 1)
	m := &Manager{clock: timeutil.RealClock{}}

	m.markSourceReady(ss, "last-source")

	if got := ss.readySources.Load(); got != sourceCount {
		t.Fatalf("ready sources = %d, want %d", got, sourceCount)
	}
	if got := ss.status(); got != LogSessionStatusActive {
		t.Fatalf("status = %v, want active", got)
	}
	m.markSourceReady(ss, "last-source")
	if got := ss.readySources.Load(); got != sourceCount {
		t.Fatalf("duplicate source changed readiness to %d", got)
	}
}
