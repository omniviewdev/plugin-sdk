package signalstest_test

import (
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest/minimal"
)

const (
	// at is the instant of the reads: a Tuesday in 2026, in microseconds.
	at   = 1_795_000_000_000_000
	step = 15_000_000
)

// pod is the subject of a pod of the connection "prod".
func pod(name string) resourcev2.Subject {
	incarnation := "uid-" + name
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: name,
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
			},
			Incarnation: &incarnation,
		},
	}
}

// window is the window of the reads of series: five points a step apart that end a step before the call's instant.
func window() signals.Window {
	return signals.Window{From: at - 5*step, To: at - step, Step: step}
}

// memory is what the minimal provider holds in these tests. api-1 has five samples, one of which the source has no
// value for; api-2 has one sample, which the source has no value for either.
func memory(p *minimal.Provider) {
	w := window()
	p.CPU["api-2"] = []minimal.Sample{{At: w.From, Missing: true}}
	p.CPU["api-1"] = []minimal.Sample{
		{At: w.From, Value: 0.1},
		{At: w.From + step, Value: 0.2},
		{At: w.From + 2*step, Missing: true},
		{At: w.From + 3*step, Value: 0.4},
		{At: w.From + 4*step, Value: 0.5},
	}
}

// fixturesOf says what the memory of the minimal provider holds, for the kit.
func fixturesOf(p *minimal.Provider) signalstest.Fixtures {
	w := window()
	return signalstest.Fixtures{
		Connection: "prod",
		Subjects: []signals.QuerySubject{
			{PluginID: "kubernetes", Subject: pod("api-1")},
			{PluginID: "kubernetes", Subject: pod("api-2")},
		},
		At:     at,
		Window: w,
		Numbers: []signalstest.Number{
			{Signal: minimal.Now, Subject: 0, Value: 0.5, ObservedAt: w.From + 4*step},
			{Signal: minimal.Now, Subject: 1, Gap: true},
		},
		Series: []signalstest.SeriesPoints{{
			Signal: minimal.CPU, Subject: 0, ObservedAt: w.From + 4*step,
			Points: []signalstest.Point{
				{At: w.From, Value: 0.1},
				{At: w.From + step, Value: 0.2},
				{At: w.From + 2*step, Gap: true},
				{At: w.From + 3*step, Value: 0.4},
				{At: w.From + 4*step, Value: 0.5},
			},
		}},
		Hold: p.Hold,
		Stream: &signalstest.Stream{
			Request: signals.OpenRequest{
				Connection: "prod",
				Origin:     signals.QuerySubject{PluginID: "kubernetes", Subject: pod("api-1")},
				Signals:    []string{minimal.Logs},
				Selection:  signals.DefaultSelection(),
				Follow:     true,
			},
			Source: p.Lines,
		},
		Events: &signalstest.Events{
			Request: signals.OpenRequest{
				Connection: "prod",
				Origin:     signals.QuerySubject{PluginID: "kubernetes", Subject: pod("api-1")},
				Signals:    []string{minimal.Events},
				Selection:  signals.DefaultSelection(),
				Since:      w.From,
				Follow:     true,
			},
			Source: p.Happened,
		},
	}
}

// newMinimal returns the minimal provider with its memory, and the fixtures that say what the memory holds.
func newMinimal() (*minimal.Provider, signalstest.Fixtures) {
	p := minimal.New()
	memory(p)
	return p, fixturesOf(p)
}
