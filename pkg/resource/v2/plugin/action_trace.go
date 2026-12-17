package plugin

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	grpcodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func startActionTrace(ctx context.Context, name string, kind trace.SpanKind, in resourcev2.ActionRequest) (context.Context, trace.Span) {
	address := in.Reference.Address
	if in.TypeTarget != nil {
		address.Provider = in.TypeTarget.Provider
		address.Type = in.TypeTarget.Type
	}
	// The connection and resource ids, and the resource name, are user data and
	// never go on a span. A custom resource's type names a third party's API
	// group, so it is reported only by class.
	kindClass := obs.KindClass(address.Type)
	attrs := []attribute.KeyValue{
		attribute.String("omniview.action.id", in.Action),
		attribute.String("omniview.plugin.id", address.Provider),
		attribute.String(obs.KeyKindClass, kindClass),
	}
	if kindClass != "crd" {
		attrs = append(attrs, attribute.String("omniview.resource.type", address.Type))
	}
	return otel.Tracer("github.com/omniviewdev/plugin-sdk/resource/v2").Start(ctx, name,
		trace.WithSpanKind(kind), trace.WithAttributes(attrs...))
}

func actionTraceErrorCode(err error) string {
	if err == nil {
		return ""
	}
	classified := domainError(err)
	if code := resourcev2.ErrorCode(classified); code != "INTERNAL" {
		return code
	}
	switch status.Code(err) {
	case grpcodes.Canceled:
		return "CANCELLED"
	case grpcodes.DeadlineExceeded:
		return "TIMEOUT"
	}
	return resourcev2.ErrorCode(err)
}

func finishActionTrace(span trace.Span, stage string, err error) {
	outcome := "success"
	if err != nil {
		outcome = "failure"
		span.SetAttributes(attribute.String("omniview.error.code", actionTraceErrorCode(err)))
		span.SetStatus(codes.Error, "action stream failed")
	}
	span.SetAttributes(attribute.String("omniview.action.stage", stage), attribute.String("omniview.action.outcome", outcome))
	span.End()
}
