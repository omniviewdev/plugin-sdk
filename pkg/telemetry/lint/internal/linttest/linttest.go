// Package linttest holds helpers shared by the analyzers' analysistest tests.
package linttest

import (
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/tools/go/analysis"
)

// Testdata returns the absolute path of pkg/telemetry/lint/testdata, which holds the GOPATH-style
// src/ tree of stub and test packages and the test registries.
func Testdata(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the linttest package")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "testdata")
}

// Registry returns the path of a registry file in the testdata directory.
func Registry(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(Testdata(t), name)
}

// SetFlag sets an analyzer flag for the duration of the test.
func SetFlag(t *testing.T, a *analysis.Analyzer, name, value string) {
	t.Helper()
	f := a.Flags.Lookup(name)
	if f == nil {
		t.Fatalf("%s has no flag %q", a.Name, name)
	}
	old := f.Value.String()
	if err := a.Flags.Set(name, value); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Flags.Set(name, old); err != nil {
			t.Error(err)
		}
	})
}
