package obs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestEndDoesNotExportErrorText(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	_, span := provider.Tracer("test").Start(context.Background(), "test")
	End(span, errors.New("token=abc123"), "PROVIDER_ERROR")
	ended := recorder.Ended()[0]
	if ended.Status().Description != "PROVIDER_ERROR" {
		t.Fatalf("unexpected status: %v", ended.Status())
	}
	if strings.Contains(fmt.Sprint(ended.Attributes(), ended.Events(), ended.Status()), "abc123") {
		t.Fatal("span contains secret")
	}
}

func TestStreamOpenedCountsAScopeValueWatchOnItsOwn(t *testing.T) {
	count := func(operation string) int {
		streamMu.Lock()
		defer streamMu.Unlock()
		return streamCounts[operation]
	}
	other := count("other")
	closeStream := StreamOpened("watch_scope_values")
	t.Cleanup(closeStream)
	if count("watch_scope_values") != 1 || count("other") != other {
		t.Fatalf("a scope value watch was counted as %d of its own and %d of other", count("watch_scope_values"), count("other")-other)
	}
	closeStream()
	closeStream()
	if count("watch_scope_values") != 0 {
		t.Fatalf("a closed watch is still counted: %d", count("watch_scope_values"))
	}
}
