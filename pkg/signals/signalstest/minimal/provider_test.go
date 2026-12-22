package minimal_test

import (
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest/minimal"
)

// This is the test that a provider has: it fills the memory of the provider, says to the kit what the memory holds, and
// runs the kit. Copy it with the provider.

const (
	at   = 1_795_000_000_000_000 // the instant of the reads, in microseconds
	step = 15_000_000            // 15 seconds
)

func pod(name string) resourcev2.Subject {
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: name,
			Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
		}},
	}
}

func TestTheMinimalProviderKeepsTheContract(t *testing.T) {
	from := int64(at - 3*step)
	p := minimal.New()
	p.CPU["api-1"] = []minimal.Sample{
		{At: from, Value: 0.25}, {At: from + step, Missing: true}, {At: from + 2*step, Value: 0.5},
	}
	p.CPU["api-2"] = []minimal.Sample{{At: from, Missing: true}} // the source has no value for api-2
	signalstest.Run(t, p, signalstest.Fixtures{
		Connection: "prod",
		Subjects: []signals.QuerySubject{
			{PluginID: "kubernetes", Subject: pod("api-1")},
			{PluginID: "kubernetes", Subject: pod("api-2")},
		},
		At:     at,
		Window: signals.Window{From: from, To: from + 2*step, Step: step},
		Numbers: []signalstest.Number{
			{Signal: minimal.Now, Subject: 0, Value: 0.5, ObservedAt: from + 2*step},
			{Signal: minimal.Now, Subject: 1, Gap: true},
		},
		Series: []signalstest.SeriesPoints{{
			Signal: minimal.CPU, Subject: 0, ObservedAt: from + 2*step,
			Points: []signalstest.Point{{At: from, Value: 0.25}, {At: from + step, Gap: true}, {At: from + 2*step, Value: 0.5}},
		}},
		Hold: p.Hold,
		Stream: &signalstest.Stream{
			Request: signals.OpenRequest{
				Connection: "prod", Origin: signals.QuerySubject{PluginID: "kubernetes", Subject: pod("api-1")},
				Signals: []string{minimal.Logs}, Selection: signals.DefaultSelection(), Follow: true,
			},
			Source: p.Lines,
		},
	})
}
