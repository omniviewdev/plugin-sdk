package baseline_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/baseline"
)

const logSource = `package p

import (
	"errors"
	"log/slog"
)

func F() {
	err := errors.New("boom")
	slog.Error("failed", "err", err)
}
`

func writeModule(t *testing.T, dir, src string) {
	t.Helper()
	files := map[string]string{
		"go.mod": "module example.com/p\n\ngo 1.22\n",
		"p.go":   src,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func run(t *testing.T, dir string) []baseline.Finding {
	t.Helper()
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	fs, err := baseline.Run(lint.Analyzers(), baseline.Config{Dir: dir, Root: dir}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestRunAndCheck(t *testing.T) {
	dir := t.TempDir()
	writeModule(t, dir, logSource)
	first := run(t, dir)
	if len(first) != 1 || first[0].Category != "raw-error" || first[0].File != "p.go" {
		t.Fatalf("findings = %+v, want one raw-error in p.go", first)
	}
	var buf strings.Builder
	if err := baseline.Write(&buf, first); err != nil {
		t.Fatal(err)
	}
	b, err := baseline.Read(strings.NewReader(buf.String()))
	if err != nil {
		t.Fatal(err)
	}

	// Shift the known finding down and add a second one: only the second is new.
	shifted := strings.Replace(logSource, "func F() {", "// moved\n\nfunc F() {", 1)
	shifted = strings.Replace(shifted, "slog.Error(\"failed\", \"err\", err)",
		"slog.Error(\"failed\", \"err\", err)\n\tslog.Error(\"again\", \"err\", err)", 1)
	writeModule(t, dir, shifted)
	res := baseline.Compare(b, run(t, dir))
	if len(res.New) != 1 || res.New[0].Line != first[0].Line+3 {
		t.Errorf("New = %+v, want only the added call (line %d)", res.New, first[0].Line+3)
	}
}

func TestRunReportsLoadErrors(t *testing.T) {
	dir := t.TempDir()
	writeModule(t, dir, "package p\n\nfunc F() { undefined() }\n")
	t.Setenv("GOWORK", "off")
	if _, err := baseline.Run(lint.Analyzers(), baseline.Config{Dir: dir, Root: dir}, "./..."); err == nil {
		t.Error("Run succeeded on a package that does not type-check")
	}
}
