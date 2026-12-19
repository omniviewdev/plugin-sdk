package telemetrytest_test

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/telemetrytest"
)

// A plugin inventory test records spans from the code under test, checks them
// against the plugin's registry fragment, and checks that raw input never
// reached the output.
func Example() {
	reg, err := registry.Parse([]byte(fragment))
	if err != nil {
		panic(err)
	}
	rec := telemetrytest.NewRecorder()
	defer func() { _ = rec.Close(context.Background()) }()

	const canary = "CANARY-pod-name-1234"
	ctx, span := rec.TracerProvider().Tracer("plugin").Start(context.Background(), "plugin.list")
	span.SetAttributes(attribute.String("omniview.outcome", "success"))
	_, page := rec.TracerProvider().Tracer("plugin").Start(ctx, "plugin.list.page")
	page.SetAttributes(attribute.Int("omniview.count_bucket", 2))
	page.End()
	span.End()

	fmt.Println("violations:", len(telemetrytest.CheckSpans(rec.Spans(), reg)))
	fmt.Println("leaks:", len(telemetrytest.Scan(telemetrytest.Data{Spans: rec.Spans()}, canary)))
	for _, e := range telemetrytest.SpanInventory(rec.Spans()) {
		fmt.Printf("%s <- %q %v\n", e.Name, e.Parent, e.Keys)
	}
	// Output:
	// violations: 0
	// leaks: 0
	// plugin.list <- "" [omniview.outcome]
	// plugin.list.page <- "plugin.list" [omniview.count_bucket]
}
