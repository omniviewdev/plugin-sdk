package telemetry

import (
	"context"
	"errors"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/pyroscope-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

func enableLabels(t testing.TB) {
	t.Helper()
	profileLabelsOn.Store(true)
	t.Cleanup(func() { profileLabelsOn.Store(false) })
}

func labelsOf(ctx context.Context) map[string]string {
	out := map[string]string{}
	pprof.ForLabels(ctx, func(k, v string) bool { out[k] = v; return true })
	return out
}

// inheritedLabels starts a goroutine from the calling goroutine, which
// inherits its pprof labels, and returns the labels line the goroutine profile
// prints for it. It is the only public view of goroutine labels.
func inheritedLabels(t *testing.T) string {
	t.Helper()
	release := make(chan struct{})
	ready := make(chan struct{})
	go func() {
		close(ready)
		<-release
	}()
	<-ready
	// Waits until the goroutine is out of the profile, not only past its last line: one that is still ending keeps its
	// labels there, and the next call would read those for its own.
	defer func() {
		close(release)
		for strings.Contains(goroutineProfile(t), "inheritedLabels.func1") {
			runtime.Gosched()
		}
	}()
	for _, block := range strings.Split(goroutineProfile(t), "\n\n") {
		if strings.Contains(block, "inheritedLabels.func1") {
			for _, line := range strings.Split(block, "\n") {
				if strings.Contains(line, "labels:") {
					return line
				}
			}
			return ""
		}
	}
	return ""
}

func goroutineProfile(t *testing.T) string {
	t.Helper()
	var buf strings.Builder
	require.NoError(t, pprof.Lookup("goroutine").WriteTo(&buf, 1))
	return buf.String()
}

func TestPhaseSetsAndRestoresLabels(t *testing.T) {
	enableLabels(t)
	root := pprof.WithLabels(context.Background(), pprof.Labels(SpanNameLabel, "resource.list"))
	pprof.SetGoroutineLabels(root)
	t.Cleanup(func() { pprof.SetGoroutineLabels(context.Background()) })
	var inside string
	Phase(root, PhaseList, func(context.Context) { inside = inheritedLabels(t) })
	assert.Contains(t, inside, `"omniview.profile.phase":"list"`)
	assert.Contains(t, inside, `"span_name":"resource.list"`)
	after := inheritedLabels(t)
	assert.NotContains(t, after, "omniview.profile.phase")
	assert.Contains(t, after, `"span_name":"resource.list"`)
}

func TestPhaseKeepsSpanNameAndCaches(t *testing.T) {
	enableLabels(t)
	root := pprof.WithLabels(context.Background(), pprof.Labels(SpanNameLabel, "resource.list"))
	a := phaseSets[PhaseGet].labels(PhaseGet, "resource.list")
	b := phaseSets[PhaseGet].labels(PhaseGet, "resource.list")
	assert.Equal(t, a, b, "label set is built once")
	assert.Equal(t, map[string]string{PhaseLabel: "get", SpanNameLabel: "resource.list"}, labelsOf(a))
	Phase(root, PhaseGet, func(context.Context) {})
}

func TestPhaseCapsNamedLabelSets(t *testing.T) {
	var s phaseLabelSets
	s.phaseOnly = phaseSets[PhaseSync].phaseOnly
	for i := range maxNamedLabelSets + 5 {
		s.labels(PhaseSync, string(rune('a'+i%26))+string(rune('A'+i/26)))
	}
	assert.Len(t, *s.named.Load(), maxNamedLabelSets)
	over := s.labels(PhaseSync, "overflow")
	assert.Equal(t, map[string]string{PhaseLabel: "sync"}, labelsOf(over))
}

func TestPhaseUnknownIsOther(t *testing.T) {
	enableLabels(t)
	called := false
	Phase(context.Background(), ProfilePhase(200), func(context.Context) { called = true })
	assert.True(t, called)
	assert.Equal(t, "other", ProfilePhase(200).String())
}

func TestPhaseRestoresOnPanic(t *testing.T) {
	enableLabels(t)
	assert.Panics(t, func() {
		Phase(context.Background(), PhaseAuth, func(context.Context) { panic("boom") })
	})
}

func TestPhaseOffCallsFn(t *testing.T) {
	profileLabelsOn.Store(false)
	called := false
	Phase(nil, PhaseExec, func(context.Context) { called = true }) //nolint:staticcheck // nil ctx is accepted
	assert.True(t, called)
}

func BenchmarkPhase(b *testing.B) {
	profileLabelsOn.Store(true)
	b.Cleanup(func() { profileLabelsOn.Store(false) })
	ctx := pprof.WithLabels(context.Background(), pprof.Labels(SpanNameLabel, "resource.list"))
	fn := func(context.Context) {}
	Phase(ctx, PhaseList, fn) // build the named label set
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		Phase(ctx, PhaseList, fn)
	}
}

func TestPhaseDoesNotAllocate(t *testing.T) {
	enableLabels(t)
	ctx := pprof.WithLabels(context.Background(), pprof.Labels(SpanNameLabel, "resource.list"))
	fn := func(context.Context) {}
	Phase(ctx, PhaseList, fn)
	assert.Zero(t, testing.AllocsPerRun(100, func() { Phase(ctx, PhaseList, fn) }))
	assert.Zero(t, testing.AllocsPerRun(100, func() { Phase(context.Background(), PhaseGet, fn) }))
}

type fakeProfiler struct{ stopped atomic.Bool }

func (f *fakeProfiler) Stop() error { f.stopped.Store(true); return nil }

func testController(
	t *testing.T, cfg Config, state *live.State,
) (*profileController, *[]*fakeProfiler, *[]pyroscope.Config) {
	t.Helper()
	cfg.PyroscopeEndpoint = "localhost:4040"
	c := newProfileController(cfg, "", state)
	var started []*fakeProfiler
	var configs []pyroscope.Config
	c.start = func(pc pyroscope.Config) (profilerHandle, error) {
		f := &fakeProfiler{}
		started = append(started, f)
		configs = append(configs, pc)
		return f, nil
	}
	t.Cleanup(func() {
		_ = c.Close()
		profileLabelsOn.Store(false)
	})
	return c, &started, &configs
}

func TestWindowGrantStopsAtDeadline(t *testing.T) {
	state := live.New(privacy.DefaultLevel)
	c, started, _ := testController(t, Config{}, state)
	_, _, err := state.Apply(live.Config{
		Generation: 1, Level: privacy.DefaultLevel,
		Profiling: live.Profiling{Mode: live.ProfilingWindow, Deadline: time.Now().Add(150 * time.Millisecond)},
	}, nil)
	require.NoError(t, err)
	require.Len(t, *started, 1, "grant change starts the profiler")
	require.False(t, (*started)[0].stopped.Load())
	assert.True(t, profileLabelsOn.Load())
	require.Eventually(t, (*started)[0].stopped.Load, 5*time.Second, 10*time.Millisecond,
		"profiler stops at the deadline with no further message")
	assert.False(t, profileLabelsOn.Load())
	assert.Len(t, *started, 1)
	_ = c
}

func TestExpiredWindowGrantDoesNotStart(t *testing.T) {
	state := live.New(privacy.DefaultLevel)
	_, started, _ := testController(t, Config{}, state)
	_, _, err := state.Apply(live.Config{
		Generation: 1, Level: privacy.DefaultLevel,
		Profiling: live.Profiling{Mode: live.ProfilingWindow, Deadline: time.Now().Add(-time.Second)},
	}, nil)
	require.NoError(t, err)
	assert.Empty(t, *started)
}

func TestGrantChangesFollowHost(t *testing.T) {
	state := live.New(privacy.DefaultLevel)
	_, started, _ := testController(t, Config{}, state)
	apply := func(gen uint64, p live.Profiling) {
		_, _, err := state.Apply(live.Config{Generation: gen, Level: privacy.DefaultLevel, Profiling: p}, nil)
		require.NoError(t, err)
	}
	apply(1, live.Profiling{Mode: live.ProfilingCohort})
	require.Len(t, *started, 1)
	apply(2, live.Profiling{Mode: live.ProfilingCohort})
	assert.Len(t, *started, 1, "same grant does not restart")
	apply(3, live.Profiling{Mode: live.ProfilingOff})
	assert.True(t, (*started)[0].stopped.Load())
	apply(4, live.Profiling{Mode: live.ProfilingCohort})
	assert.Len(t, *started, 2)
}

func TestEnvDecidesBeforeFirstGrant(t *testing.T) {
	state := live.New(privacy.DefaultLevel)
	c, started, _ := testController(t, Config{Profiling: true}, state)
	require.NoError(t, c.reconcile())
	assert.Len(t, *started, 1)
	_, _, err := state.Apply(live.Config{Generation: 1, Level: privacy.DefaultLevel,
		Profiling: live.Profiling{Mode: live.ProfilingOff}}, nil)
	require.NoError(t, err)
	assert.True(t, (*started)[0].stopped.Load(), "a grant overrides the env")
}

func TestWindowMutexBlock(t *testing.T) {
	state := live.New(privacy.DefaultLevel)
	_, started, configs := testController(t, Config{}, state)
	t.Cleanup(func() { runtime.SetMutexProfileFraction(0); runtime.SetBlockProfileRate(0) })
	_, _, err := state.Apply(live.Config{Generation: 1, Level: privacy.DefaultLevel,
		Profiling: live.Profiling{Mode: live.ProfilingWindow, MutexBlock: true,
			Deadline: time.Now().Add(time.Hour)}}, nil)
	require.NoError(t, err)
	require.Len(t, *started, 1)
	assert.Contains(t, (*configs)[0].ProfileTypes, pyroscope.ProfileMutexCount)
	assert.Contains(t, (*configs)[0].ProfileTypes, pyroscope.ProfileBlockDuration)
	assert.Equal(t, windowMutexFraction, runtime.SetMutexProfileFraction(-1))

	_, _, err = state.Apply(live.Config{Generation: 2, Level: privacy.DefaultLevel,
		Profiling: live.Profiling{Mode: live.ProfilingCohort}}, nil)
	require.NoError(t, err)
	assert.True(t, (*started)[0].stopped.Load())
	assert.Len(t, *started, 2)
	assert.NotContains(t, (*configs)[1].ProfileTypes, pyroscope.ProfileMutexCount, "cohort never samples mutex or block")
	assert.Equal(t, 0, runtime.SetMutexProfileFraction(-1))
}

func TestCohortIgnoresMutexBlockFlag(t *testing.T) {
	state := live.New(privacy.DefaultLevel)
	_, _, configs := testController(t, Config{}, state)
	_, _, err := state.Apply(live.Config{Generation: 1, Level: privacy.DefaultLevel,
		Profiling: live.Profiling{Mode: live.ProfilingCohort, MutexBlock: true}}, nil)
	require.NoError(t, err)
	require.Len(t, *configs, 1)
	assert.NotContains(t, (*configs)[0].ProfileTypes, pyroscope.ProfileMutexCount)
}

func TestStartFailureReturnsErrorAndRetries(t *testing.T) {
	state := live.New(privacy.DefaultLevel)
	c, _, _ := testController(t, Config{Profiling: true}, state)
	fail := true
	c.start = func(pyroscope.Config) (profilerHandle, error) {
		if fail {
			return nil, errors.New("down")
		}
		return &fakeProfiler{}, nil
	}
	require.Error(t, c.reconcile())
	assert.False(t, profileLabelsOn.Load())
	fail = false
	require.NoError(t, c.reconcile())
	assert.True(t, profileLabelsOn.Load())
}

func TestProfileTags(t *testing.T) {
	tags := profileTags(Config{ServiceVersion: "1.2.3", HostVersion: "0.9.0"}, "client")
	assert.Equal(t, "1.2.3", tags["service_version"])
	assert.Equal(t, "0.9.0", tags["omniview_host_version"])
	assert.Equal(t, "client", tags["omniview_client_id"])
	assert.NotContains(t, profileTags(Config{}, ""), "service_version")
}
