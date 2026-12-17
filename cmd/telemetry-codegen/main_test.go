package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	fixture = "../../pkg/telemetry/codegen/testdata/registry.yaml"
	starter = "../../pkg/telemetry/registry/starter.yaml"
	example = "../../pkg/telemetry/codegen/testdata/example"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestWriteThenCheck(t *testing.T) {
	dir := t.TempDir()
	if code, _, stderr := runCLI("-registry", fixture, "-out", dir, "-now", "2027-01-01"); code != 0 {
		t.Fatalf("write exit %d: %s", code, stderr)
	}
	for _, f := range []string{
		"go/telemetrykeys/keys_gen.go", "ts/telemetry.gen.ts", "alloy/allowed_keys.txt",
		"alloy/redaction.alloy", "schema/frontend-span.schema.json", "CATALOG.md",
	} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	if code, _, stderr := runCLI("-registry", fixture, "-out", dir, "-check", "-now", "2027-01-01"); code != 0 {
		t.Fatalf("check on fresh output exit %d: %s", code, stderr)
	}
	ts := filepath.Join(dir, "ts", "telemetry.gen.ts")
	writeFile(t, ts, "// edited by hand\n")
	code, _, stderr := runCLI("-registry", fixture, "-out", dir, "-check", "-now", "2027-01-01")
	if code != 1 || !strings.Contains(stderr, "out of date") || !strings.Contains(stderr, "telemetry.gen.ts") {
		t.Fatalf("drift: exit %d, %s", code, stderr)
	}
	if err := os.Remove(filepath.Join(dir, "CATALOG.md")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ = runCLI("-registry", fixture, "-out", dir, "-check", "-now", "2027-01-01"); code != 1 {
		t.Fatal("missing file not reported as drift")
	}
}

func TestCatalogToStdout(t *testing.T) {
	code, out, _ := runCLI("-registry", fixture, "-catalog", "-now", "2027-01-01")
	if code != 0 || !strings.Contains(out, "`resource.list`") || !strings.Contains(out, "omniview.connection.ref") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestExpired(t *testing.T) {
	code, out, _ := runCLI("-registry", fixture, "-expired", "-now", "2027-01-01")
	if code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("before expiry: exit %d %q", code, out)
	}
	code, out, _ = runCLI("-registry", fixture, "-expired", "-now", "2027-07-01")
	if code != 0 || !strings.Contains(out, "ui.interaction") {
		t.Fatalf("after expiry: exit %d %q", code, out)
	}
	if code, _, _ = runCLI("-registry", fixture, "-expired", "-fail-expired", "-now", "2027-07-01"); code != 1 {
		t.Fatalf("-fail-expired exit %d", code)
	}
	// Generation still works with expired entries, warning on stderr.
	code, _, stderr := runCLI("-registry", fixture, "-out", t.TempDir(), "-now", "2027-07-01")
	if code != 0 || !strings.Contains(stderr, "expired:") {
		t.Fatalf("gen with expired: exit %d %q", code, stderr)
	}
}

func TestValidationErrors(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	writeFile(t, bad, `version: 1
attributes:
  omniview.x: {type: string, class: secret, owner: core}
spans:
  s.one: {owner: core, attributes: [omniview.missing]}
`)
	code, _, stderr := runCLI("-registry", bad, "-out", t.TempDir())
	if code != 1 || !strings.Contains(stderr, "class") || !strings.Contains(stderr, "omniview.missing") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	unknown := filepath.Join(t.TempDir(), "unknown.yaml")
	writeFile(t, unknown, "version: 1\nbogus: true\n")
	if code, _, _ = runCLI("-registry", unknown, "-out", t.TempDir()); code != 1 {
		t.Fatalf("unknown field exit %d", code)
	}
}

func TestStrictWarnings(t *testing.T) {
	warn := filepath.Join(t.TempDir(), "warn.yaml")
	writeFile(t, warn, `version: 1
attributes:
  omniview.k: {type: string, class: technical, owner: core}
metrics:
  omniview.m: {instrument: histogram, unit: ms, owner: core, expires: never, attributes: [omniview.k]}
`)
	if code, _, stderr := runCLI("-registry", warn, "-out", t.TempDir()); code != 0 || stderr == "" {
		t.Fatalf("warnings should not fail by default: %d %q", code, stderr)
	}
	if code, _, _ := runCLI("-registry", warn, "-out", t.TempDir(), "-strict"); code != 1 {
		t.Fatalf("-strict exit %d", code)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"-registry", fixture},                            // no -out
		{"-registry", "does-not-exist.yaml", "-out", "x"}, // missing file
		{"-registry", fixture, "-now", "tomorrow"},        // bad date
		{"-nope"}, // unknown flag
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestStarterRegistryIsClean(t *testing.T) {
	code, _, stderr := runCLI("-registry", starter, "-out", t.TempDir(), "-strict", "-fail-expired", "-now", "2026-12-17")
	if code != 0 {
		t.Fatalf("starter registry: exit %d\n%s", code, stderr)
	}
}

// TestCommittedExampleUpToDate keeps codegen/testdata/example (the example output for the starter
// registry) in step with the registry and the generator.
func TestCommittedExampleUpToDate(t *testing.T) {
	code, _, stderr := runCLI("-registry", starter, "-out", example, "-check")
	if code != 0 {
		t.Fatalf("example output is stale; run: go run ./cmd/telemetry-codegen"+
			" -registry pkg/telemetry/registry/starter.yaml -out pkg/telemetry/codegen/testdata/example\n%s", stderr)
	}
}

// failWriter rejects every write, like stdout on a full disk.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestOutputErrorsExitUsage(t *testing.T) {
	var errb bytes.Buffer
	for _, args := range [][]string{
		{"-registry", fixture, "-catalog"},
		{"-registry", fixture, "-expired", "-now", "2099-01-01"},
		{"-registry", fixture, "-out", t.TempDir(), "-now", "2027-01-01"},
	} {
		if code := run(args, failWriter{}, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2 when stdout fails", args, code)
		}
	}
}
