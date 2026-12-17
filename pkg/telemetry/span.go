package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/errclass"
)

// StartOp starts an operation span on tracer and returns a finisher that
// records the outcome and error class, then ends the span. Call it as
// "defer end(&err)" with a named error result. A nil context is replaced by
// context.Background().
func StartOp(
	ctx context.Context, tracer trace.Tracer, name string, attrs ...attribute.KeyValue,
) (context.Context, func(*error)) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, span := tracer.Start(ctx, name, trace.WithAttributes(attrs...))
	return ctx, func(errp *error) {
		var err error
		if errp != nil {
			err = *errp
		}
		End(span, err)
	}
}

// End records the outcome of err and its class on span, then ends it.
func End(span trace.Span, err error) {
	defer span.End()
	if !span.IsRecording() {
		return
	}
	if err == nil {
		span.SetAttributes(errclass.Success().Attributes()...)
		return
	}
	RecordError(span, err)
}

// RecordError puts err's outcome, error type and Go type on span. A failure or
// a timeout also sets the span status to Error with the error type as its
// description; a cancellation leaves the status alone. No error text goes on
// the span. It is a no-op for a nil error.
func RecordError(span trace.Span, err error) errclass.Class {
	if err == nil {
		return errclass.Success()
	}
	class := errclass.Classify(err)
	if !span.IsRecording() {
		return class
	}
	span.SetAttributes(class.Attributes()...)
	span.SetAttributes(errclass.GoType(err))
	if class.Failed() {
		span.SetStatus(otelcodes.Error, class.ErrorType)
	}
	return class
}
