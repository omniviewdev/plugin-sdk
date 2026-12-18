package registry_test

import (
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

func TestStarterRegistryValid(t *testing.T) {
	r, err := registry.Parse(registry.StarterYAML)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range r.Validate().Warnings() {
		t.Logf("warning: %s", w)
	}
	if len(r.Spans) < 10 {
		t.Errorf("starter registry has %d spans, want >= 10", len(r.Spans))
	}
	for _, m := range []string{
		"omniview.startup.phase.duration", "omniview.binding.duration", "omniview.ui.frame.duration",
		"omniview.ui.long_frame.count", "omniview.ui.interaction.latency", "omniview.ipc.heartbeat.rtt",
		"omniview.stall.count", "omniview.plugin.load.duration", "omniview.process.memory.rss",
	} {
		if _, ok := r.Metrics[m]; !ok {
			t.Errorf("contract section 7 metric %s missing", m)
		}
	}
	for _, s := range []string{
		"resource.list", "resource.get", "resource.watch", "exec.session", "logs.stream",
		"plugin.load", "plugin.crash", "binding.call", "startup", "action.run",
	} {
		if _, ok := r.Spans[s]; !ok {
			t.Errorf("span %s missing", s)
		}
	}
	if exp := r.Expired(time.Now()); len(exp) != 0 {
		t.Errorf("starter registry has expired entries: %v", exp)
	}
}

const minimal = `
version: 1
resource: [service.name]
forbidden: [host.name]
attributes:
  service.name: {type: string, class: public, owner: core}
  omniview.outcome: {type: enum, values: [success, error], class: technical, owner: core}
  omniview.connection.ref: {type: string, class: local, owner: core}
  omniview.session.id: {type: string, class: pseudonymous, owner: core}
spans:
  resource.list:
    owner: core
    expires: never
    attributes: [omniview.outcome, omniview.connection.ref]
metrics:
  omniview.binding.duration:
    instrument: histogram
    unit: ms
    buckets: [1, 2, 5]
    owner: core
    expires: 2027-01-01
    attributes: [omniview.outcome]
events:
  plugin.crash: {level: error, class: technical, attributes: [omniview.outcome]}
`

func TestParseMinimalAndDefaults(t *testing.T) {
	r, err := registry.Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Spans["resource.list"].Sampling; got != registry.SamplingHead {
		t.Errorf("default sampling = %q", got)
	}
	if got := r.SpanNames(); len(got) != 1 || got[0] != "resource.list" {
		t.Errorf("SpanNames = %v", got)
	}
}

func TestExpired(t *testing.T) {
	r, err := registry.Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Expired(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)); len(got) != 0 {
		t.Errorf("expired before date: %v", got)
	}
	got := r.Expired(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if len(got) != 1 || got[0].Name != "omniview.binding.duration" || got[0].Kind != "metric" {
		t.Fatalf("expired on date = %v", got)
	}
	if !strings.Contains(got[0].String(), "expired 2027-01-01") {
		t.Errorf("String() = %q", got[0].String())
	}
}

func TestPolicy(t *testing.T) {
	r, err := registry.Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	p := r.Policy()
	cases := []struct {
		sig       registry.Signal
		name, key string
		want      bool
	}{
		{registry.SignalSpan, "resource.list", "omniview.outcome", true},
		{registry.SignalSpan, "resource.list", "omniview.connection.ref", true},
		{registry.SignalSpan, "resource.list", "omniview.session.id", false},
		{registry.SignalSpan, "resource.get", "omniview.outcome", false},
		{registry.SignalMetric, "omniview.binding.duration", "omniview.outcome", true},
		{registry.SignalMetric, "omniview.binding.duration", "omniview.connection.ref", false},
		{registry.SignalEvent, "plugin.crash", "omniview.outcome", true},
		{registry.SignalResource, "", "service.name", true},
		{registry.SignalResource, "", "host.name", false},
		{registry.SignalResource, "", "omniview.outcome", false},
	}
	for _, c := range cases {
		if got := p.Allowed(c.sig, c.name, c.key); got != c.want {
			t.Errorf("Allowed(%s,%s,%s) = %v, want %v", c.sig, c.name, c.key, got, c.want)
		}
	}
	if !p.Declared(registry.SignalSpan, "resource.list") || p.Declared(registry.SignalSpan, "nope") {
		t.Error("Declared wrong")
	}
	if c, ok := p.ClassOf("omniview.connection.ref"); !ok || c != registry.ClassLocal {
		t.Errorf("ClassOf = %v %v", c, ok)
	}
	if _, ok := p.ClassOf("undeclared"); ok {
		t.Error("ClassOf undeclared ok")
	}
	if p.Uploadable("omniview.connection.ref") || !p.Uploadable("omniview.outcome") ||
		p.Uploadable("host.name") || p.Uploadable("undeclared") {
		t.Error("Uploadable wrong")
	}
	if !p.Uploadable("omniview.session.id") {
		t.Error("pseudonymous keys are uploadable (signal rules decide)")
	}
	if got := p.UploadableKeys(); strings.Join(got, ",") != "omniview.outcome,omniview.session.id,service.name" {
		t.Errorf("UploadableKeys = %v", got)
	}
	a, _ := p.Attribute("omniview.outcome")
	if !a.AllowsValue("success") || a.AllowsValue("boom") {
		t.Error("AllowsValue wrong")
	}
	if !p.Forbidden("host.name") {
		t.Error("Forbidden wrong")
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       []string // substrings expected in the error
	}{
		{"bad version", `version: 2`, []string{"unsupported version 2"}},
		{"unknown field", "version: 1\nbogus: 1\n", []string{"field bogus not found"}},
		{"bad type and class", `
version: 1
attributes:
  a.b: {type: float, class: secret, owner: core}
`, []string{`type "float"`, `class "secret"`}},
		{"bad ident", `
version: 1
attributes:
  a.b: {type: string, class: technical, owner: core, ident: lowerCase}
`, []string{`ident "lowerCase" must be an exported identifier`}},
		{"enum without values", `
version: 1
attributes:
  a.b: {type: enum, class: technical, owner: core}
`, []string{"enum must declare values"}},
		{"values on string", `
version: 1
attributes:
  a.b: {type: string, values: [x], class: technical, owner: core}
`, []string{"values are only allowed on enum"}},
		{"duplicate enum value", `
version: 1
attributes:
  a.b: {type: enum, values: [x, x], class: technical, owner: core}
`, []string{"duplicate enum value"}},
		{"bad names", `
version: 1
attributes:
  A.B: {type: string, class: technical, owner: Core}
`, []string{"dotted lower-case", "owner \"Core\""}},
		{"undeclared reference", `
version: 1
spans:
  resource.list: {owner: core, expires: never, attributes: [nope]}
`, []string{`attribute "nope" is not declared`}},
		{"bad expiry and sampling", `
version: 1
spans:
  a.b: {owner: core, expires: tomorrow, sampling: sometimes, attributes: []}
  c.d: {owner: core, attributes: []}
`, []string{`expires "tomorrow"`, `sampling "sometimes"`, "expires is required"}},
		{"metric checks", `
version: 1
attributes:
  omniview.session.id: {type: string, class: pseudonymous, owner: core}
metrics:
  m.one:
    {instrument: histogram, unit: msec, buckets: [1, 5, 5, 2], owner: core, expires: never,
     attributes: [omniview.session.id]}
  m.two: {instrument: counter, unit: ms, buckets: [1], owner: core, expires: never, attributes: []}
  m.three: {instrument: meter, unit: "{frame}", owner: core, expires: never, attributes: []}
`, []string{`unit "msec"`, "strictly ascending", "pseudonymous", "only allowed on histograms", `instrument "meter"`}},
		{"non-finite buckets", `
version: 1
metrics:
  m.nan: {instrument: histogram, unit: ms, buckets: [.nan], owner: core, expires: never, attributes: []}
  m.inf: {instrument: histogram, unit: ms, buckets: [-.inf, 1, .inf], owner: core, expires: never, attributes: []}
`, []string{"m.nan.buckets[0]", "m.inf.buckets[0]", "m.inf.buckets[2]", "not a finite number"}},
		{"aggregation checks", `
version: 1
metrics:
  m.one:
    {instrument: histogram, unit: ms, aggregation: exponential, buckets: [1, 2], owner: core, expires: never,
     attributes: []}
  m.two: {instrument: counter, unit: ms, aggregation: exponential, owner: core, expires: never, attributes: []}
  m.three: {instrument: histogram, unit: ms, aggregation: base2, owner: core, expires: never, attributes: []}
`, []string{
			"exponential histogram has no buckets", "exponential is only allowed on histograms", `aggregation "base2"`,
		}},
		{"values_from checks", `
version: 1
attributes:
  a.b: {type: enum, values: [x], values_from: spans, class: technical, owner: core}
  c.d: {type: string, values_from: metrics, class: technical, owner: core}
`, []string{"values_from is only allowed on string", `values_from "metrics"`}},
		{"event checks", `
version: 1
events:
  e.one: {level: loud, class: technical, attributes: []}
`, []string{`level "loud"`}},
		{"forbidden declared", `
version: 1
forbidden: [host.name]
resource: [nope]
attributes:
  host.name: {type: string, class: local, owner: core}
`, []string{"also declared", `"nope" is not declared`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := registry.Parse([]byte(c.yaml))
			if err == nil {
				t.Fatal("expected error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error missing %q:\n%v", w, err)
				}
			}
		})
	}
}

func TestUnitsAccepted(t *testing.T) {
	for _, u := range []string{"ms", "s", "By", "By/s", "1", "%", "{frame}", "{stall}", "KiBy", "{item}/s"} {
		y := "version: 1\nmetrics:\n  m.x: {instrument: counter, unit: \"" + u +
			"\", owner: core, expires: never, attributes: []}\n"
		if _, err := registry.Parse([]byte(y)); err != nil {
			t.Errorf("unit %q rejected: %v", u, err)
		}
	}
}

func TestWarnings(t *testing.T) {
	y := `
version: 1
attributes:
  omniview.plugin.id: {type: string, class: public, owner: core}
metrics:
  m.h: {instrument: histogram, unit: ms, owner: core, expires: never, attributes: [omniview.plugin.id]}
`
	r, err := registry.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	ws := r.Validate().Warnings()
	if len(ws) != 2 {
		t.Fatalf("warnings = %v", ws)
	}
}

func TestExponentialAndBoundedStringsDoNotWarn(t *testing.T) {
	y := `
version: 1
attributes:
  omniview.span.operation: {type: string, values_from: spans, class: technical, owner: core}
spans:
  resource.list: {owner: core, expires: never, attributes: []}
metrics:
  m.h:
    {instrument: histogram, unit: ms, aggregation: exponential, owner: core, expires: never,
     attributes: [omniview.span.operation]}
  m.e:
    {instrument: histogram, unit: ms, aggregation: explicit, buckets: [1, 2], owner: core, expires: never,
     attributes: []}
`
	r, err := registry.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if is := r.Validate(); len(is) != 0 {
		t.Fatalf("issues = %v", is)
	}
	if !r.Metrics["m.h"].Exponential() || r.Metrics["m.e"].Exponential() {
		t.Error("Exponential() is wrong")
	}
	p := r.Policy()
	if !p.Exponential("m.h") || p.Exponential("m.e") || p.Exponential("m.none") {
		t.Error("Policy.Exponential is wrong")
	}
	a, _ := p.Attribute("omniview.span.operation")
	if !a.Bounded() || !p.FromDeclared(a, "resource.list") || p.FromDeclared(a, "resource.get") {
		t.Error("values_from spans is not enforced")
	}
}

func TestEmptyDocument(t *testing.T) {
	if _, err := registry.Parse(nil); err == nil {
		t.Fatal("expected error for empty document")
	}
}
