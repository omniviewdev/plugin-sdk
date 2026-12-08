package settings_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/settings"
)

const quick = time.Millisecond

func newTestProvider(t *testing.T, declared ...settings.Setting) settings.Provider {
	t.Helper()
	byID := make(map[string]settings.Setting, len(declared))
	for _, s := range declared {
		byID[s.ID] = s
	}
	p := settings.NewProvider(settings.ProviderOpts{
		PluginID:       "test",
		PluginSettings: []settings.Category{{ID: "plugin", Settings: byID}},
	})
	t.Cleanup(func() { _ = p.(interface{ Close() error }).Close() })
	return p
}

func twoSettings() []settings.Setting {
	return []settings.Setting{
		{ID: "paths", Type: settings.Text, Default: []string{"a"}},
		{ID: "theme", Type: settings.Text, Default: "light"},
	}
}

func collect(t *testing.T, p settings.Provider, match settings.Matcher) (*[]settings.ChangeSet, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var got []settings.ChangeSet
	cancel := p.Subscribe(match, func(_ context.Context, set settings.ChangeSet) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, set)
	})
	t.Cleanup(cancel)
	return &got, &mu
}

func flush(t *testing.T, p settings.Provider) {
	t.Helper()
	n, ok := p.(interface {
		Flush(context.Context) error
	})
	if ok {
		require.NoError(t, n.Flush(t.Context()))
	}
}

func TestSubscribeOnlySeesItsKeysWithOldAndNew(t *testing.T) {
	p := newTestProvider(t, twoSettings()...)
	got, mu := collect(t, p, settings.Keys("paths"))

	require.NoError(t, p.SetSetting("theme", "dark"))
	require.NoError(t, p.SetSetting("paths", []string{"a", "b"}))
	flush(t, p)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, *got, 1, "the unrelated theme change must not reach the paths subscriber")
	change, ok := (*got)[0].Get("paths")
	require.True(t, ok)
	require.Equal(t, []string{"a"}, change.Old)
	require.Equal(t, []string{"a", "b"}, change.New)
	require.Equal(t, []string{"paths"}, (*got)[0].Keys())
}

func TestUnchangedAndBaselineCommitsTellNobody(t *testing.T) {
	p := newTestProvider(t, twoSettings()...)
	got, mu := collect(t, p, settings.AnyKey())

	require.NoError(t, p.SetSetting("theme", "light")) // same as the default
	_, err := p.CommitSettings(settings.WithBaseline(t.Context()), map[string]any{"theme": "dark"}, nil)
	require.NoError(t, err)
	value, err := p.GetSettingValue("theme")
	require.NoError(t, err)
	require.Equal(t, "dark", value, "a baseline commit still sets the value")
	flush(t, p)

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, *got)
}

func TestFailedCommitTellsNobody(t *testing.T) {
	p := newTestProvider(t, twoSettings()...)
	got, mu := collect(t, p, settings.AnyKey())

	_, err := p.CommitSettings(t.Context(), map[string]any{"theme": "dark"}, func(map[string]any) error { return context.DeadlineExceeded })
	require.Error(t, err)
	flush(t, p)

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, *got)
}

func TestWatchDecodesTypedValues(t *testing.T) {
	p := newTestProvider(t, twoSettings()...)
	seen := make(chan settings.Typed[[]string], 1)
	cancel := settings.Watch(p, "paths", func(_ context.Context, change settings.Typed[[]string]) { seen <- change })
	t.Cleanup(cancel)

	require.NoError(t, p.SetSetting("paths", []string{"x"}))
	change := <-seen
	require.Equal(t, []string{"a"}, change.Old)
	require.Equal(t, []string{"x"}, change.New)
}

func TestChangesDuringARunningHandlerAreFoldedAndNotLost(t *testing.T) {
	n := settings.NewNotifier(settings.NotifierOptions{Debounce: quick})
	t.Cleanup(n.Close)
	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var deliveries []settings.ChangeSet
	n.Subscribe(settings.AnyKey(), func(_ context.Context, set settings.ChangeSet) {
		mu.Lock()
		deliveries = append(deliveries, set)
		first := len(deliveries) == 1
		mu.Unlock()
		if first {
			close(entered)
			<-release
		}
	})

	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 1, New: 2}}))
	<-entered
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 2, New: 3}}))
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 3, New: 4}}))
	close(release)
	require.NoError(t, n.Flush(t.Context()))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, deliveries, 2, "one delivery at a time, the later changes folded into one")
	last, _ := deliveries[1].Get("k")
	require.Equal(t, settings.Change{Old: 2, New: 4}, last, "old is the first value seen, new the last")
}

func TestChangeThatReturnsToItsOldValueIsDropped(t *testing.T) {
	n := settings.NewNotifier(settings.NotifierOptions{Debounce: time.Hour, MaxDelay: time.Hour})
	t.Cleanup(n.Close)
	var calls atomic.Int32
	n.Subscribe(settings.AnyKey(), func(context.Context, settings.ChangeSet) { calls.Add(1) })

	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: "a", New: "b"}}))
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: "b", New: "a"}}))
	require.NoError(t, n.Flush(t.Context()))
	require.Zero(t, calls.Load())
}

func TestEveryDeliveryIsOrdered(t *testing.T) {
	n := settings.NewNotifier(settings.NotifierOptions{Debounce: quick})
	t.Cleanup(n.Close)
	var mu sync.Mutex
	last := 0
	var concurrent, overlap, disordered atomic.Int32
	n.Subscribe(settings.AnyKey(), func(_ context.Context, set settings.ChangeSet) {
		if concurrent.Add(1) > 1 {
			overlap.Add(1)
		}
		defer concurrent.Add(-1)
		change, _ := set.Get("k")
		mu.Lock()
		defer mu.Unlock()
		if change.New.(int) <= last {
			disordered.Add(1)
		}
		last = change.New.(int)
	})
	for i := 1; i <= 200; i++ {
		n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: i - 1, New: i}}))
	}
	require.NoError(t, n.Flush(t.Context()))
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 200, last, "the last value is never lost")
	require.Zero(t, overlap.Load())
	require.Zero(t, disordered.Load(), "a later value never arrives before an earlier one")
}

func TestCloseWaitsForHandlerAndNothingRunsAfter(t *testing.T) {
	n := settings.NewNotifier(settings.NotifierOptions{Debounce: quick})
	entered := make(chan struct{})
	var finished atomic.Bool
	var after atomic.Int32
	n.Subscribe(settings.AnyKey(), func(ctx context.Context, _ settings.ChangeSet) {
		if finished.Load() {
			after.Add(1)
			return
		}
		close(entered)
		<-ctx.Done() // Close ends the context of the handler that runs
		finished.Store(true)
	})
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 1, New: 2}}))
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 2, New: 3}})) // pending while the first runs
	<-entered
	n.Close()
	require.True(t, finished.Load(), "Close returns only after the running handler returned")
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 3, New: 4}}))
	require.NoError(t, n.Flush(t.Context()))
	require.Zero(t, after.Load(), "no handler starts after Close")
}

func TestCancelRacingCloseNeverStartsHandlerAfterClose(t *testing.T) {
	for range 200 {
		n := settings.NewNotifier(settings.NotifierOptions{Debounce: time.Microsecond})
		var closed, late atomic.Bool
		cancels := make([]func(), 0, 4)
		for range 4 {
			cancels = append(cancels, n.Subscribe(settings.AnyKey(), func(context.Context, settings.ChangeSet) {
				if closed.Load() {
					late.Store(true)
				}
			}))
		}
		n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 1, New: 2}}))
		var wg sync.WaitGroup
		for _, cancel := range cancels {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cancel()
			}()
		}
		n.Close()
		closed.Store(true)
		wg.Wait()
		time.Sleep(time.Millisecond) // a timer that escaped Close would start its handler (and panic the WaitGroup) here
		require.False(t, late.Load(), "no handler runs after Close returned")
	}
}

func TestCancelStopsOnlyThatSubscription(t *testing.T) {
	n := settings.NewNotifier(settings.NotifierOptions{Debounce: quick})
	t.Cleanup(n.Close)
	var cancelled, kept atomic.Int32
	cancel := n.Subscribe(settings.AnyKey(), func(context.Context, settings.ChangeSet) { cancelled.Add(1) })
	n.Subscribe(settings.AnyKey(), func(context.Context, settings.ChangeSet) { kept.Add(1) })
	cancel()
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 1, New: 2}}))
	require.NoError(t, n.Flush(t.Context()))
	require.Zero(t, cancelled.Load())
	require.Equal(t, int32(1), kept.Load())
}

func TestPanickingHandlerDoesNotStopLaterDeliveries(t *testing.T) {
	n := settings.NewNotifier(settings.NotifierOptions{Debounce: quick})
	t.Cleanup(n.Close)
	var calls atomic.Int32
	n.Subscribe(settings.AnyKey(), func(context.Context, settings.ChangeSet) {
		if calls.Add(1) == 1 {
			panic("boom")
		}
	})
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 1, New: 2}}))
	require.NoError(t, n.Flush(t.Context()))
	n.Publish(settings.NewChangeSet(map[string]settings.Change{"k": {Old: 2, New: 3}}))
	require.NoError(t, n.Flush(t.Context()))
	require.Equal(t, int32(2), calls.Load())
}

func TestResetSettingTellsSubscribers(t *testing.T) {
	p := newTestProvider(t, twoSettings()...)
	require.NoError(t, p.SetSetting("theme", "dark"))
	got, mu := collect(t, p, settings.Keys("theme"))
	require.NoError(t, p.(interface{ ResetSetting(string) error }).ResetSetting("theme"))
	flush(t, p)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, *got, 1)
	change, _ := (*got)[0].Get("theme")
	require.Equal(t, settings.Change{Old: "dark", New: "light"}, change)
}

// Commits race on the provider; whatever order they apply in, the subscriber ends on the value the provider holds.
func TestConcurrentCommitsNeverLoseTheFinalValue(t *testing.T) {
	for round := 0; round < 400; round++ {
		p := settings.NewProvider(settings.ProviderOpts{
			PluginID:       "test",
			PluginSettings: []settings.Category{{ID: "plugin", Settings: map[string]settings.Setting{"n": {ID: "n", Type: settings.Integer, Default: 0}}}},
		})
		var mu sync.Mutex
		var seen any
		cancel := p.Subscribe(settings.Keys("n"), func(_ context.Context, set settings.ChangeSet) {
			change, _ := set.Get("n")
			mu.Lock()
			seen = change.New
			mu.Unlock()
		})
		var wg sync.WaitGroup
		for i := 1; i <= 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = p.SetSetting("n", i)
			}()
		}
		wg.Wait()
		require.NoError(t, p.(interface{ Flush(context.Context) error }).Flush(t.Context()))
		held, err := p.GetSettingValue("n")
		require.NoError(t, err)
		mu.Lock()
		require.Equal(t, held, seen, "round %d: the subscriber's last value is the provider's", round)
		mu.Unlock()
		cancel()
		p.(interface{ Close() error }).Close()
	}
}
