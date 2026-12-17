package deadinstruments_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/deadinstruments"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/lint/internal/linttest"
)

// load loads packages from the GOPATH-style testdata tree, as analysistest does.
func load(t *testing.T, patterns ...string) []*packages.Package {
	t.Helper()
	gopath := linttest.Testdata(t)
	cfg := &packages.Config{
		Mode: packages.LoadSyntax,
		Dir:  filepath.Join(gopath, "src"),
		Env:  append(os.Environ(), "GOPATH="+gopath, "GO111MODULE=off", "GOPROXY=off", "GOFLAGS="),
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		t.Fatal(err)
	}
	if n := packages.PrintErrors(pkgs); n > 0 {
		t.Fatalf("%d package load errors", n)
	}
	return pkgs
}

func TestExportedInstrumentRecordedElsewhere(t *testing.T) {
	res := deadinstruments.Find(load(t, "metrics/inst", "metrics/user"))
	if res.Instruments != 1 || len(res.Findings) != 0 {
		t.Fatalf("Find = %+v, want 1 instrument and no findings", res)
	}
}

func TestExportedInstrumentNeverRecorded(t *testing.T) {
	res := deadinstruments.Find(load(t, "metrics/inst"))
	if len(res.Findings) != 1 {
		t.Fatalf("Find = %+v, want one finding", res)
	}
	got := res.Findings[0].String()
	want := `dead-instrument: histogram "omniview.binding.duration" (LoadDuration) ` +
		`is never recorded in the loaded packages`
	if !strings.HasSuffix(got, want) || !strings.Contains(got, "inst.go:") {
		t.Errorf("finding = %q, want suffix %q", got, want)
	}
}
