package registry_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/registry"
)

func TestSensitive(t *testing.T) {
	cases := map[string]bool{
		"connection_id":             true,
		"connection":                true,
		"omniview.connection.id":    true,
		"omniview.connection.ref":   false,
		"connection.state":          false,
		"resource.id":               true,
		"resource_id":               true,
		"resource_key":              true,
		"resource.namespace":        true,
		"namespace":                 true,
		"namespace_count":           false,
		"pod.name":                  true,
		"url.path":                  true,
		"http.response.status_code": false,
		"plugin_id":                 false,
		"session_id":                false,
		"omniview.outcome":          false,
		"auth.strategy":             false,
		"selector":                  true,
		"cluster":                   true,
		"user.email":                true,
		"error.type":                false,
		"resource_type":             false,
	}
	for k, want := range cases {
		if _, got := registry.Sensitive(k); got != want {
			t.Errorf("Sensitive(%q) = %v, want %v", k, got, want)
		}
	}
}

func TestSplit(t *testing.T) {
	got := registry.Split("omniview.connectionID_HTTPServer")
	want := []string{"omniview", "connection", "id", "http", "server"}
	if len(got) != len(want) {
		t.Fatalf("Split = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Split = %v, want %v", got, want)
		}
	}
}

func TestParse(t *testing.T) {
	if _, err := registry.Parse([]byte("version: 2\n")); err == nil {
		t.Error("version 2 accepted")
	}
	if _, err := registry.Parse([]byte("version: 1\nattributes:\n  a:\n    class: secret\n")); err == nil {
		t.Error("unknown class accepted")
	}
	r, err := registry.Parse([]byte(`version: 1
attributes:
  a:
    type: string
    class: local
  b:
    type: enum
    values: [x]
    class: technical
`))
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsLocal("a") || r.IsLocal("b") || !r.AllowsSensitive("b") || r.AllowsSensitive("c") {
		t.Errorf("unexpected classification: %+v", r.Attributes)
	}
}

func TestFindWalksUp(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "telemetry"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, registry.DefaultPath), []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(root, "backend", "pkg", "x")
	src := &registry.Source{Path: registry.DefaultPath}
	r, err := src.Find(pkg)
	if err != nil || r == nil {
		t.Fatalf("Find = %v, %v", r, err)
	}
	missing := &registry.Source{Path: filepath.Join(root, "missing.yaml")}
	if r2, err2 := missing.Find(pkg); r2 != nil || !errors.Is(err2, registry.ErrNotFound) {
		t.Fatalf("missing registry: %v, %v", r2, err2)
	}
}

func TestRealRegistryParses(t *testing.T) {
	for _, p := range []string{"../../testdata/real-registry.yaml", "../../testdata/test-registry.yaml"} {
		if _, err := registry.Load(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}
