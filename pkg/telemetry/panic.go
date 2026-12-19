package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"runtime"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	sdkdiag "github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
)

const (
	// panicFrameLimit bounds the function frames kept in a panic summary.
	panicFrameLimit = 5
	// panicCallerDepth bounds the frames read from the panicking goroutine.
	panicCallerDepth = 64
	// panicFingerprintBytes is the fingerprint length before hex encoding.
	panicFingerprintBytes = 8

	// PanicSpanName is the span recorded for a recovered panic.
	PanicSpanName = "sdk.panic"
)

//nolint:gochecknoglobals // process-wide diagnostics instrument
var panics, _ = sdkdiag.Default().Counter("omniview.plugin.self.sdk.panics", "1")

// PanicSummary describes a recovered panic without its value, file paths or
// arguments: the value's Go type, the innermost function names below the
// panic and a stable hash of them that groups repeats of the same crash.
type PanicSummary struct {
	Type        string
	Frames      []string
	Fingerprint string
}

// SummarizePanic summarizes recovered. Call it from the deferred function that
// recovered the panic, before the stack unwinds: it reads the stack of the
// panicking goroutine.
func SummarizePanic(recovered any) PanicSummary {
	pcs := make([]uintptr, panicCallerDepth)
	n := runtime.Callers(1, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var out []string
	pastPanic := false
	for {
		frame, more := frames.Next()
		fn := frame.Function
		switch {
		case fn == "runtime.gopanic":
			pastPanic = true
		case pastPanic && fn != "" && !strings.HasPrefix(fn, "runtime."):
			out = append(out, fn)
		}
		if !more || len(out) == panicFrameLimit {
			break
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(out, "\n")))
	return PanicSummary{
		Type:        fmt.Sprintf("%T", recovered),
		Frames:      out,
		Fingerprint: hex.EncodeToString(sum[:panicFingerprintBytes]),
	}
}

// RecordPanic counts a recovered panic as sdk.panics and records the summary
// as an error span named PanicSpanName. operation names the code that
// panicked: a static, registry-style name. The panic value is never recorded.
func RecordPanic(ctx context.Context, operation string, s PanicSummary) {
	if ctx == nil {
		ctx = context.Background()
	}
	op := strings.NewReplacer(".", "_", "-", "_").Replace(strings.ToLower(operation))
	if !sdkdiag.ValidValue(op) {
		op = "other"
	}
	panics.Add(1, sdkdiag.Attr{Key: sdkdiag.KeyOperation, Value: op})
	_, span := otel.Tracer(obs.TracerName).Start(ctx, PanicSpanName)
	defer span.End()
	if !span.IsRecording() {
		return
	}
	span.SetAttributes(
		attribute.String("operation", op),
		attribute.String("panic.type", s.Type),
		attribute.String("panic.frames", strings.Join(s.Frames, " < ")),
		attribute.String("panic.fingerprint", s.Fingerprint),
	)
	span.SetStatus(otelcodes.Error, "panic")
}

// Go runs fn in a new goroutine. A panic in fn is recovered and recorded as a
// summary (value type, top function names, fingerprint) with RecordPanic, and
// is not re-raised: the goroutine ends and the process keeps running. The
// panic value and stack text are never recorded. It also reports
// DEGRADED(panic_recovered) to Health; call Health().Recover to clear it.
//
// name must be a static, registry-style name such as "resource.watch" (at most
// 32 lowercase letters, digits, '.', '_' and '-', starting with a letter); never
// build it from request data. It becomes the operation attribute of the
// sdk.panics counter and the panic span, with '.' and '-' written as '_'; an
// invalid name is recorded as "other".
func Go(ctx context.Context, name string, fn func(context.Context)) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				RecordPanic(ctx, name, SummarizePanic(r))
				Health().Degrade(HealthPanicRecovered, HealthScopePlugin)
			}
		}()
		fn(ctx)
	}()
}
