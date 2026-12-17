package codegen_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/codegen"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

//nolint:gochecknoglobals // the standard golden-file flag, read by go test -update
var update = flag.Bool("update", false, "rewrite golden files")

// writeFile creates path's directory and writes data, failing the test on error.
func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) *registry.Registry {
	t.Helper()
	r, err := registry.LoadFile("testdata/registry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func goldenOpts() codegen.Options {
	return codegen.Options{
		Source:        "registry.yaml",
		BlockedValues: []string{`\beyJ[A-Za-z0-9_\-]{5,}`, `[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`},
	}
}

func TestGolden(t *testing.T) {
	files, err := codegen.Generate(fixture(t), goldenOpts())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range codegen.Files() {
		golden := filepath.Join("testdata", "golden", filepath.FromSlash(name))
		got := files[name]
		if *update {
			writeFile(t, golden, got)
			continue
		}
		want, rerr := os.ReadFile(golden)
		if rerr != nil {
			t.Fatalf("%s: %v (run go test ./pkg/telemetry/codegen -update)", name, rerr)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from golden; run go test ./pkg/telemetry/codegen -update and review the diff"+
				"\n--- got ---\n%s", name, got)
		}
	}
}

func TestDeterministic(t *testing.T) {
	a, _ := codegen.Generate(fixture(t), goldenOpts())
	for i := 0; i < 5; i++ {
		b, _ := codegen.Generate(fixture(t), goldenOpts())
		for k := range a {
			if !bytes.Equal(a[k], b[k]) {
				t.Fatalf("%s not deterministic", k)
			}
		}
	}
}

func TestValueIdent(t *testing.T) {
	cases := map[string]string{
		"2-10": "2To10", "1001+": "1001Plus", "2.5-5s": "2p5To5s", "not_found": "NotFound", "c17+": "C17Plus",
		"r90-120": "R90To120", "500ms-1s": "500msTo1s", "off": "Off", "kube-system": "KubeSystem", "0": "0",
	}
	for in, want := range cases {
		if got := codegen.ValueIdent(in); got != want {
			t.Errorf("codegen.ValueIdent(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"omniview.op.domain":           "OpDomain",
		"error.type":                   "ErrorType",
		"omniview.ui.long_frame.count": "UILongFrameCount",
		"omniview.session.id":          "SessionID",
	} {
		if got := codegen.Ident(in); got != want {
			t.Errorf("codegen.Ident(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCollisionDetected(t *testing.T) {
	r, err := registry.Parse([]byte(`
version: 1
attributes:
  omniview.a_b: {type: string, class: technical, owner: core}
  omniview.a.b: {type: string, class: technical, owner: core}
`))
	if err != nil {
		t.Fatal(err)
	}
	if _, gerr := codegen.GoConstants(r, codegen.Options{}); gerr == nil || !strings.Contains(gerr.Error(), "AttrAB") {
		t.Fatalf("expected collision error, got %v", gerr)
	}
}

func TestIdentOverrideResolvesCollision(t *testing.T) {
	r, err := registry.Parse([]byte(`
version: 1
attributes:
  error.class: {type: string, class: technical, owner: core}
  error_class: {type: enum, values: [timeout], class: technical, owner: core, ident: ErrorClassLegacy}
spans:
  s.one: {owner: core, expires: never, attributes: [error_class]}
`))
	if err != nil {
		t.Fatal(err)
	}
	goSrc, err := codegen.GoConstants(r, codegen.Options{})
	if err != nil {
		t.Fatalf("go: %v", err)
	}
	for _, want := range []string{
		`AttrErrorClass = attribute.Key("error.class")`,
		`AttrErrorClassLegacy = attribute.Key("error_class")`,
		"ErrorClassLegacyTimeout",
		"SpanSOne: {AttrErrorClassLegacy}",
	} {
		if !strings.Contains(string(goSrc), want) {
			t.Errorf("go output lacks %q", want)
		}
	}
	ts, err := codegen.TypeScript(r, codegen.Options{})
	if err != nil {
		t.Fatalf("ts: %v", err)
	}
	for _, want := range []string{`ErrorClassLegacy: "error_class"`, "export type ErrorClassLegacy ="} {
		if !strings.Contains(string(ts), want) {
			t.Errorf("ts output lacks %q", want)
		}
	}
}

func TestAlloyAndAllowListExcludeLocal(t *testing.T) {
	r := fixture(t)
	al := string(codegen.AllowList(r, codegen.Options{}))
	if strings.Contains(al, "omniview.connection.ref") || !strings.Contains(al, "\nomniview.outcome\n") ||
		!strings.Contains(al, "omniview.session.id") {
		t.Errorf("allow-list:\n%s", al)
	}
	alloy := string(codegen.AlloyRedaction(r, goldenOpts()))
	for _, want := range []string{
		`otelcol.processor.redaction "registry"`, "allow_all_keys = false", `"omniview.outcome",`,
		"blocked_values", `"\\beyJ`,
	} {
		if !strings.Contains(alloy, want) {
			t.Errorf("alloy lacks %q:\n%s", want, alloy)
		}
	}
	if strings.Contains(alloy, "connection.ref") {
		t.Error("local key in relay allow-list")
	}
}

func TestJSONSchemaShape(t *testing.T) {
	b, err := codegen.JSONSchema(fixture(t), codegen.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties struct {
			Name struct {
				Enum []string `json:"enum"`
			} `json:"name"`
		} `json:"properties"`
		OneOf []json.RawMessage         `json:"oneOf"`
		Defs  map[string]map[string]any `json:"$defs"`
	}
	if err = json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	// resource.list is host/plugin only, so only ui.interaction is accepted.
	if strings.Join(s.Properties.Name.Enum, ",") != "ui.interaction" || len(s.OneOf) != 1 {
		t.Errorf("frontend spans %v (%d variants)", s.Properties.Name.Enum, len(s.OneOf))
	}
	if s.Defs["omniview.cache.hit"]["type"] != "boolean" || s.Defs["omniview.load.ratio"]["type"] != "number" {
		t.Errorf("defs %v", s.Defs)
	}
}

func TestStarterRegistryGenerates(t *testing.T) {
	r, err := registry.Parse(registry.StarterYAML)
	if err != nil {
		t.Fatal(err)
	}
	files, err := codegen.Generate(r, codegen.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(files[codegen.FileGo], []byte("CountBucket1001Plus")) ||
		!bytes.Contains(files[codegen.FileTS], []byte("MachineCPUClassValues")) {
		t.Error("expected identifiers missing")
	}
	if !bytes.Contains(files[codegen.FileCatalog], []byte("`omniview.binding.duration`")) {
		t.Error("catalog lacks metric")
	}
}

// TestGeneratedGoCompiles builds the Go output of the starter registry in a
// throwaway module that uses this module's go.sum (no network needed).
func TestGeneratedGoCompiles(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not in PATH")
	}
	r, err := registry.Parse(registry.StarterYAML)
	if err != nil {
		t.Fatal(err)
	}
	src, err := codegen.GoConstants(r, codegen.Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sum, err := os.ReadFile("../../../go.sum")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "go.sum"), sum)
	writeFile(t, filepath.Join(dir, "go.mod"),
		[]byte("module gencheck\n\ngo 1.27.0\n\nrequire go.opentelemetry.io/otel v1.47.0\n"))
	writeFile(t, filepath.Join(dir, "telemetrykeys", "keys_gen.go"), src)
	use := `package main

import (
	"fmt"

	"gencheck/telemetrykeys"
)

func main() {
	kv := telemetrykeys.AttrOutcome.String(telemetrykeys.OutcomeSuccess)
	fmt.Println(kv.Key, telemetrykeys.SpanResourceList, telemetrykeys.MetricBindingDurationBuckets,
		len(telemetrykeys.SpanAttributes))
}
`
	writeFile(t, filepath.Join(dir, "cmd", "main.go"), []byte(use))
	cmd := exec.CommandContext(t.Context(), goBin, "vet", "-mod=mod", "./...")
	cmd.Dir = dir
	// The caller's GOPROXY is kept: with a cold module cache the throwaway
	// module has to download OpenTelemetry (go.sum above pins it).
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	if out, verr := cmd.CombinedOutput(); verr != nil {
		t.Fatalf("generated Go does not build: %v\n%s", verr, out)
	}
}

func TestIdentifierCollisions(t *testing.T) {
	cases := []struct {
		name, yaml, want string
		ts               bool
	}{
		{"metric unit vs metric", `
version: 1
metrics:
  m: {instrument: counter, unit: "1", owner: core, expires: never, attributes: []}
  m.unit: {instrument: counter, unit: "1", owner: core, expires: never, attributes: []}
`, "MetricMUnit", false},
		{"metric buckets vs metric", `
version: 1
metrics:
  m: {instrument: histogram, unit: ms, buckets: [1, 2], owner: core, expires: never, attributes: []}
  m.buckets: {instrument: counter, unit: "1", owner: core, expires: never, attributes: []}
`, "MetricMBuckets", false},
		{"ts enum type vs fixed name", `
version: 1
attributes:
  omniview.span.name: {type: enum, values: [x], class: public, owner: core}
`, "SpanName", true},
		{"ts enum values vs enum type", `
version: 1
attributes:
  omniview.a: {type: enum, values: [x], class: public, owner: core}
  omniview.a.values: {type: enum, values: [y], class: public, owner: core}
`, "AValues", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := registry.Parse([]byte(c.yaml))
			if err != nil {
				t.Fatal(err)
			}
			if c.ts {
				_, err = codegen.TypeScript(r, codegen.Options{})
			} else {
				_, err = codegen.GoConstants(r, codegen.Options{})
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want collision on %s, got %v", c.want, err)
			}
		})
	}
}

func TestJSONSchemaWithoutFrontendSpans(t *testing.T) {
	r, err := registry.Parse([]byte(`
version: 1
spans:
  s.one: {sources: [host], owner: core, expires: never, attributes: []}
`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := codegen.JSONSchema(r, codegen.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err = json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if _, ok := s["not"]; !ok || s["oneOf"] != nil || s["properties"] != nil {
		t.Errorf("want a schema that rejects everything, got %s", b)
	}
}
