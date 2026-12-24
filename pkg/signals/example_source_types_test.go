package signals_test

import (
	"fmt"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// A plugin that offers two products: one Form, with a SourceType for each that names its fields.
func ExampleSourceType() {
	form := signals.Form{
		Fields: []signals.SettingField{
			{Name: "url", Display: "Address", Type: signals.SettingURL, Required: true},
			// Not Required here: a host built before types shows it for a Prometheus too.
			{Name: "username", Display: "Instance username", Type: signals.SettingText},
		},
		CredentialSlots: []signals.CredentialSlot{{Name: "token"}},
		Types: []signals.SourceType{
			{
				ID: "prometheus", Name: "Prometheus", Description: "A metrics server you run.", Icon: "SiPrometheus",
				Kinds:  []signals.Kind{signals.KindSeries, signals.KindNumeric},
				Fields: []signals.SourceField{{Name: "url", Required: true, Example: "https://prometheus.example.com"}},
			},
			{
				ID: "grafana_cloud", Name: "Grafana Cloud", Description: "The hosted metrics of a Grafana Cloud account.",
				Icon: "SiGrafana", Kinds: []signals.Kind{signals.KindSeries, signals.KindNumeric}, SignInRequired: true,
				Fields: []signals.SourceField{
					{Name: "url", Required: true, Example: "https://prometheus-prod-01.grafana.net"},
					{Name: "username", Required: true, Help: "The number of your Prometheus instance."},
				},
			},
		},
	}
	fmt.Println("form:", form.Validate())
	fmt.Println("a Prometheus:", form.CheckSave(signals.Datasource{
		ID: "d1", Name: "Production", Type: "prometheus", CredentialSlot: "token",
		Values: []signals.SettingValue{{Name: "url", Value: "https://prometheus.example.com"}},
	}))

	// What a test of it found: the steps, and one number that the source says now.
	result := signals.TestResult{
		OK: true,
		Checks: []signals.TestCheck{
			{Step: signals.CheckAnswered, Result: signals.CheckPassed, Milliseconds: 34},
			{Step: signals.CheckSignedIn, Result: signals.CheckPassed, Milliseconds: 41},
			{Step: signals.CheckHasData, Result: signals.CheckPassed, Milliseconds: 120},
		},
		Sample: &signals.TestSample{
			Name: "Targets up", Unit: "count", Value: 12,
			Points: []signals.SamplePoint{{Time: 1_700_000_000_000_000, Value: 11}, {Time: 1_700_000_060_000_000, Value: 12}},
		},
	}
	saved := signals.ConfigureRequest{Connection: "prod", Test: &signals.Datasource{ID: "d1"}}
	fmt.Println("test:", signals.ConfigureResponse{Test: &result}.Validate(saved))
	// Output:
	// form: <nil>
	// a Prometheus: <nil>
	// test: <nil>
}

// What a connection's plugin found, from what it already reads: names, and nothing that was contacted.
func ExampleFoundSources() {
	found := signals.FoundSources{Sources: []signals.FoundSource{
		{
			Type: "prometheus", Name: "prometheus", Where: "Ingress monitoring/prometheus",
			Address: "https://prometheus.example.com",
		},
		// Only the inside of the cluster reaches it, so it has no address.
		{Type: "grafana", Name: "grafana", Where: "Service monitoring/grafana"},
	}}
	fmt.Println(found.Validate())
	// Output: <nil>
}
