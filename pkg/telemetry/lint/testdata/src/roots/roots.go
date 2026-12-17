package roots

import (
	"context"

	"go.opentelemetry.io/otel/trace"
)

var tracer trace.Tracer

func writeTerminal(data []byte) {
	_, span := tracer.Start(context.Background(), "exec.WriteTerminal") // want `root-span: span started from context.Background\(\) in a function with no ctx`
	defer span.End()
}
