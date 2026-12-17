package metricunits

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/otelx"
)

func TestInstrumentMatchesRegistrySpellings(t *testing.T) {
	cases := []struct {
		declared, method string
		want             bool
	}{
		{"updown_counter", "Int64UpDownCounter", true},
		{"updowncounter", "Int64UpDownCounter", true},
		{"counter", "Int64ObservableCounter", true},
		{"counter", "Float64ObservableCounter", true},
		{"updown_counter", "Int64ObservableUpDownCounter", true},
		{"gauge", "Int64ObservableGauge", true},
		{"observable", "Int64ObservableGauge", true},
		{"counter", "Int64ObservableUpDownCounter", false},
		{"counter", "Int64ObservableGauge", false},
		{"histogram", "Int64Counter", false},
		{"counter", "Int64UpDownCounter", false},
	}
	for _, c := range cases {
		kind, ok := otelx.InstrumentKind(c.method)
		if !ok {
			t.Fatalf("%s: not an instrument method", c.method)
		}
		if got := instrumentMatches(c.declared, otelx.MeterCall{Method: c.method, Kind: kind}); got != c.want {
			t.Errorf("instrumentMatches(%q, %s) = %v, want %v", c.declared, c.method, got, c.want)
		}
	}
}
