package baseline_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/baseline"
)

func finding(file string, line int, category, msg string) baseline.Finding {
	return baseline.NewFinding("/repo", "/repo/"+file, line, 1, category, category+": "+msg)
}

func TestNewFinding(t *testing.T) {
	f := finding("pkg/a.go", 3, "raw-error", "raw error value logged by Errorw")
	if f.File != "pkg/a.go" || f.Message != "raw error value logged by Errorw" {
		t.Errorf("NewFinding = %+v", f)
	}
	outside := baseline.NewFinding("/repo", "/elsewhere/b.go", 1, 1, "x", "x: m")
	if outside.File != "/elsewhere/b.go" {
		t.Errorf("file outside root = %q, want it unchanged", outside.File)
	}
	if got, want := f.String(), "pkg/a.go:3:1: raw-error: raw error value logged by Errorw"; got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
}

func TestKeyIgnoresLines(t *testing.T) {
	a := finding("a.go", 10, "unended-span", `span "s" started at line 10 is not ended on this return`)
	b := finding("a.go", 42, "unended-span", `span "s" started at line 40 is not ended on this return`)
	if a.Key() != b.Key() {
		t.Errorf("keys differ:\n%s\n%s", a.Key(), b.Key())
	}
	if c := finding("b.go", 10, "unended-span", a.Message); c.Key() == a.Key() {
		t.Error("key does not include the file")
	}
}

func TestRoundTripAndCompare(t *testing.T) {
	old := []baseline.Finding{
		finding("a.go", 1, "raw-error", "m1"),
		finding("a.go", 5, "raw-error", "m1"),
		finding("b.go", 2, "sensitive-key", "m2"),
	}
	var buf bytes.Buffer
	if err := baseline.Write(&buf, old); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(buf.String(), "#") {
		t.Errorf("baseline has no header:\n%s", buf.String())
	}
	b, err := baseline.Read(&buf)
	if err != nil {
		t.Fatal(err)
	}

	moved := []baseline.Finding{
		finding("a.go", 11, "raw-error", "m1"),
		finding("a.go", 15, "raw-error", "m1"),
		finding("a.go", 20, "raw-error", "m1"), // a third copy is new
		finding("c.go", 1, "raw-error", "m1"),  // same message, other file: new
	}
	res := baseline.Compare(b, moved)
	if len(res.New) != 2 || res.New[0].Line != 20 || res.New[1].File != "c.go" {
		t.Errorf("New = %+v", res.New)
	}
	if res.Fixed != 1 {
		t.Errorf("Fixed = %d, want 1 (b.go finding gone)", res.Fixed)
	}
}

func TestReadRejectsMalformed(t *testing.T) {
	if _, err := baseline.Read(strings.NewReader("# header\nnot a baseline line\n")); err == nil {
		t.Error("malformed line accepted")
	}
}

func TestCountByCategory(t *testing.T) {
	got := baseline.CountByCategory([]baseline.Finding{
		finding("a.go", 1, "raw-error", "m"), finding("a.go", 2, "raw-error", "m"), finding("a.go", 3, "x", "m"),
	})
	if got["raw-error"] != 2 || got["x"] != 1 {
		t.Errorf("CountByCategory = %v", got)
	}
}
