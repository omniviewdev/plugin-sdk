package telemetry_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	otelcodes "go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/errclass"
)

func spanAttrs(s sdktrace.ReadOnlySpan) map[string]string {
	out := map[string]string{}
	for _, kv := range s.Attributes() {
		out[string(kv.Key)] = kv.Value.String()
	}
	return out
}

func TestStartOpRecordsOutcomeAndClass(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	tracer := tp.Tracer("test")

	op := func(err error) {
		_, end := telemetry.StartOp(context.Background(), tracer, "resource.get")
		end(&err)
	}
	op(nil)
	op(fmt.Errorf("get: %w", context.Canceled))
	op(errors.New("secret text from a provider"))
	_, end := telemetry.StartOp(nil, tracer, "nil.ctx") //nolint:staticcheck // nil context is replaced
	end(nil)

	spans := rec.Ended()
	if len(spans) != 4 {
		t.Fatalf("%d spans", len(spans))
	}
	ok := spanAttrs(spans[0])
	if ok[errclass.KeyOutcome] != errclass.OutcomeSuccess || ok[errclass.KeyErrorType] != "" ||
		spans[0].Status().Code != otelcodes.Unset {
		t.Fatalf("success span: %v %v", ok, spans[0].Status())
	}
	canceled := spanAttrs(spans[1])
	if canceled[errclass.KeyOutcome] != errclass.OutcomeCanceled || spans[1].Status().Code != otelcodes.Unset {
		t.Fatalf("canceled span: %v %v", canceled, spans[1].Status())
	}
	failed := spanAttrs(spans[2])
	if failed[errclass.KeyOutcome] != errclass.OutcomeError || failed[errclass.KeyErrorType] != errclass.TypeUnknown {
		t.Fatalf("failed span: %v", failed)
	}
	if failed[errclass.KeyGoType] != "*errors.errorString" {
		t.Fatalf("go type: %v", failed)
	}
	if st := spans[2].Status(); st.Code != otelcodes.Error || st.Description != errclass.TypeUnknown {
		t.Fatalf("status %v", st)
	}
	for _, s := range spans {
		for _, kv := range s.Attributes() {
			if kv.Value.String() == "secret text from a provider" {
				t.Fatal("error text reached a span")
			}
		}
		if len(s.Events()) != 0 {
			t.Fatalf("unexpected events %v", s.Events())
		}
	}
	if spanAttrs(spans[3])[errclass.KeyOutcome] != errclass.OutcomeSuccess {
		t.Fatal("nil ctx span")
	}
}

func TestRecordErrorReturnsTheClassEvenWhenNotRecording(t *testing.T) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	_, span := tp.Tracer("t").Start(context.Background(), "x")
	if c := telemetry.RecordError(span, context.DeadlineExceeded); c != errclass.OfType(errclass.TypeTimeout) {
		t.Fatalf("class %+v", c)
	}
	if c := telemetry.RecordError(span, nil); c != errclass.Success() {
		t.Fatalf("nil class %+v", c)
	}
	telemetry.End(span, errors.New("x"))
}
