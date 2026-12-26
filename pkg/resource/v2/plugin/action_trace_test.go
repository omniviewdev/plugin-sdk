package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
)

type traceFailureProvider struct {
	streamProvider
	ready      bool
	eventError bool
	// hold keeps the producer running after its error event, as the host that has read the
	// terminal event stops reading and cancels the stream.
	hold bool
}

func (p *traceFailureProvider) StreamAction(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
	if p.ready {
		select {
		case out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "ready"}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if p.eventError {
		select {
		case out <- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: "error", Error: &resourcev2.ResourceOperationError{Code: "UNAVAILABLE", Message: "event-secret-message"}}:
			if p.hold {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return errors.New("native-secret-error")
}

func (*traceFailureProvider) ClassifyError(error) error {
	return resourcev2.NewError("UNAVAILABLE", "classified-secret-message")
}

// spanEndWaiter closes a channel when a span of the given name ends. The server's span ends when
// its handler returns, which can be after the client has seen the end of the stream, so a test
// that reads a server span has to wait for that end. The product cannot guarantee the order: the
// client and the server may be in different processes.
type spanEndWaiter struct {
	name string
	done chan struct{}
	once sync.Once
}

func (*spanEndWaiter) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (w *spanEndWaiter) OnEnd(s sdktrace.ReadOnlySpan) {
	if s.Name() == w.name {
		w.once.Do(func() { close(w.done) })
	}
}
func (*spanEndWaiter) Shutdown(context.Context) error   { return nil }
func (*spanEndWaiter) ForceFlush(context.Context) error { return nil }

func TestActionStreamTracePropagationAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		name, stage             string
		ready, eventError, hold bool
	}{
		{"before readiness", "pre_ready", false, false, false},
		{"after readiness", "post_ready", true, false, false},
		{"error event", "post_ready", true, true, false},
		{"error event while the producer runs", "post_ready", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			serverEnded := &spanEndWaiter{name: "resource.action.stream.server", done: make(chan struct{})}
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder), sdktrace.WithSpanProcessor(serverEnded))
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(context.Background()) })

			s := grpc.NewServer()
			RegisterServer(s, &traceFailureProvider{ready: tc.ready, eventError: tc.eventError, hold: tc.hold})
			client := NewClient(pipe(t, s))
			request := actionInput()
			request.Input.Map["secret"] = resourcev2.Value{Kind: "string", String: "input-secret-value"}
			ctx := acceptedCatalogContext(context.Background(), t, client, request.Route)
			out := make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 4)
			err := client.StreamAction(ctx, request, out)
			if tc.ready {
				// After readiness the outcome is an error event, whether the producer sent
				// it or returned the error and the SDK sent it: the stream itself succeeds.
				if err != nil {
					t.Fatalf("error event changed stream result: %v", err)
				}
				if len(out) != 2 {
					t.Fatalf("expected readiness and error events, got %d", len(out))
				}
				<-out // readiness
				event := <-out
				// An error that the producer returned says nothing of how far it came.
				want := sdkaction.EventUnknown
				if tc.eventError {
					want = sdkaction.EventError
				}
				if event.Type != want || resourcev2.ErrorCode(event.Error) != "UNAVAILABLE" {
					t.Fatalf("error event changed: %#v", event)
				}
			} else if resourcev2.ErrorCode(err) != "UNAVAILABLE" {
				t.Fatalf("error classification: %v", err)
			}
			select {
			case <-serverEnded.done:
			case <-t.Context().Done():
				t.Fatal("the server span did not end")
			}
			var clientSpan, serverSpan sdktrace.ReadOnlySpan
			for _, span := range recorder.Ended() {
				switch span.Name() {
				case "resource.action.stream.client":
					clientSpan = span
				case "resource.action.stream.server":
					serverSpan = span
				}
			}
			if clientSpan == nil || serverSpan == nil {
				t.Fatal("missing action stream spans")
			}
			if serverSpan.Parent().SpanID() != clientSpan.SpanContext().SpanID() || serverSpan.SpanContext().TraceID() != clientSpan.SpanContext().TraceID() {
				t.Fatal("server span is not linked to client span")
			}
			for _, span := range []sdktrace.ReadOnlySpan{clientSpan, serverSpan} {
				attributes := fmt.Sprint(span.Attributes())
				events := fmt.Sprint(span.Events())
				if !strings.Contains(attributes, tc.stage) || !strings.Contains(attributes, "UNAVAILABLE") {
					t.Fatalf("missing stage or classification: %s", attributes)
				}
				if span.Status().Code != codes.Error || !strings.Contains(attributes, "failure") {
					t.Fatalf("missing failure status: %v %s", span.Status(), attributes)
				}
				for _, secret := range []string{"native-secret-error", "classified-secret-message", "event-secret-message", "input-secret-value"} {
					if strings.Contains(attributes+events+span.Status().Description, secret) {
						t.Fatalf("trace leaked %q", secret)
					}
				}
			}
			eventName := "action.provider.failure"
			if tc.ready {
				eventName = "action.provider.error"
			}
			if !strings.Contains(fmt.Sprint(serverSpan.Events()), eventName) {
				t.Fatal("missing classified provider failure")
			}
		})
	}
}

func TestStartActionTraceCarriesNoIdentifiers(t *testing.T) {
	for _, tc := range []struct{ name, typ, class string }{
		{"built-in kind", "core::v1::Pod", "core"},
		{"custom resource", "acme.example.com::v1::Widget", "crd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(context.Background()) })

			request := resourcev2.ActionRequest{
				Route:  resourcev2.AccessRoute{Connection: "conn-secret-context"},
				Action: "restart",
				Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
					Provider: "kubernetes", Type: tc.typ, ID: "resource-secret-name",
				}},
			}
			_, span := startActionTrace(context.Background(), "test", trace.SpanKindClient, request)
			span.End()
			ended := recorder.Ended()[0]
			attrs := map[string]string{}
			for _, kv := range ended.Attributes() {
				attrs[string(kv.Key)] = kv.Value.AsString()
			}
			for _, key := range []string{"omniview.connection.id", "omniview.resource.id"} {
				if _, ok := attrs[key]; ok {
					t.Fatalf("span carries %s: %v", key, attrs)
				}
			}
			if got := fmt.Sprint(attrs); strings.Contains(got, "secret") {
				t.Fatalf("span carries an identifier: %s", got)
			}
			if attrs["omniview.resource.kind_class"] != tc.class {
				t.Fatalf("kind class = %q, want %q", attrs["omniview.resource.kind_class"], tc.class)
			}
			if _, raw := attrs["omniview.resource.type"]; raw == (tc.class == "crd") {
				t.Fatalf("raw type presence wrong for %s: %v", tc.class, attrs)
			}
		})
	}
}
