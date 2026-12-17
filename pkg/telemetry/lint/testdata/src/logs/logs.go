package logs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/hashicorp/go-hclog"
	"go.uber.org/zap"

	"github.com/omniviewdev/plugin-sdk/log"
)

type classified struct{ Class string }

func Classify(err error) string     { return "internal" }
func ClassifyError(err error) []any { return []any{"error.type", "internal"} }
func Scrub(err error) error         { return err }

func zapCalls(err error) {
	zap.L().Error("list failed", zap.Error(err))                               // want `raw-error: raw error in Error\(...\) field logged by Error \(error level`
	zap.L().Warn("list failed", zap.NamedError("cause", err))                  // want `raw-error: raw error in NamedError`
	zap.S().Errorw("list failed", "error", err)                                // want `raw-error: raw error value logged by Errorw`
	zap.S().Warnw("list failed", "err", err.Error())                           // want `raw-error: err.Error\(\) text logged by Warnw \(warn level`
	zap.S().Errorf("list failed: %v", err)                                     // want `raw-error: raw error value logged by Errorf`
	zap.S().Errorw(fmt.Sprintf("list failed: %v", err))                        // want `raw-error: error text formatted with fmt.Sprintf`
	zap.S().Errorw("list failed", "error.type", Classify(err))                 // ok: classified
	zap.S().Errorw("list failed", ClassifyError(err)...)                       // ok: classified fields
	zap.S().Errorw("list failed", "error", Scrub(err))                         // ok: scrubbed
	zap.S().Errorw("list failed", "error.message", err)                        // ok: key declared class: local
	zap.S().Debugw("list failed", "error", err)                                // ok: debug stays local
	zap.L().Debug("list failed", zap.Error(err))                               // ok: debug
	zap.S().Warnw("list failed", append([]any{"attempt", 1}, "error", err)...) // want `raw-error: raw error value`
}

func otherLoggers(ctx context.Context, h hclog.Logger, s *slog.Logger, l log.Logger, err error) {
	h.Error("plugin crashed", "error", err)                     // want `raw-error`
	h.Warn("plugin slow", "attempt", 3)                         // ok
	s.Error("rpc failed", "err", err)                           // want `raw-error`
	s.ErrorContext(ctx, "rpc failed", slog.Any("err", err))     // want `raw-error: raw error in Any`
	slog.Error("rpc failed", "err", err)                        // want `raw-error`
	l.Error(ctx, "rpc failed", log.Error(err))                  // want `raw-error: raw error in Error\(...\) field`
	l.Errorw(ctx, "rpc failed", "error", err)                   // want `raw-error`
	l.Warnw(ctx, "rpc canceled", "error", ctx.Err())            // ok: sentinel
	l.Errorw(ctx, "rpc failed", "error", errors.Join(err, err)) // want `raw-error: raw error value`
	l.Errorw(ctx, "rpc failed", "error.type", "internal")
	_ = classified{}
}

func formatting(err error, connectionID, ns string) {
	zap.S().Warnw("x", "errorType", fmt.Sprintf("%T", err))                                               // ok: type name only
	zap.S().Warnw("x", "detail", fmt.Sprintf("%d: %v", 3, err))                                           // want `raw-error: error text formatted with fmt.Sprintf`
	zap.S().Warnw("tunnel ended", append([]any{"connection", connectionID}, "error.type", "internal")...) // want `sensitive-log-key: log key "connection" carries a raw connection id`
	zap.S().Errorw("x", "resource_id", ns)                                                                // want `sensitive-log-key: log key "resource_id"`
	zap.S().Errorw("x", "namespace", ns)                                                                  // ok: declared class: local
	zap.S().Errorw("x", "reason", "queue_overflow", "kind", "add")                                        // ok: constant values
	zap.L().Error("x", zap.String("pod.name", ns))                                                        // want `sensitive-log-key: log key "pod.name"`
	zap.S().Debugw("x", "connection", connectionID)                                                       // ok: debug
}
