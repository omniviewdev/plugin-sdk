package telemetrytest_test

import (
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// fakeT records failures instead of failing the real test. Fatal panics so
// the calling goroutine stops, like the real one.
type fakeT struct {
	testing.TB
	failed bool
	msg    string
}

func (f *fakeT) Helper() {}
func (f *fakeT) Errorf(format string, args ...any) {
	f.failed = true
	f.msg += fmt.Sprintf(format, args...)
}
func (f *fakeT) Fatalf(format string, args ...any) {
	f.Errorf(format, args...)
	panic("fakeT.Fatalf")
}
func (f *fakeT) Fatal(args ...any) {
	f.failed = true
	f.msg += fmt.Sprint(args...)
	panic("fakeT.Fatal")
}

func traceEventAttr(k, v string) trace.SpanStartEventOption {
	return trace.WithAttributes(attribute.String(k, v))
}
