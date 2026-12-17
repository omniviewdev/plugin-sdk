package interceptors

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/metadata"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const (
	mdKeyRequestID      = "omniview-request-id"
	mdKeyRequesterID    = "omniview-requester-id"
	mdKeyConnectionID   = "omniview-connection-id"
	mdKeyConnectionData = "omniview-connection-data"
	mdKeyResourceKey    = "omniview-resource-key"
)

// useServerPluginContext extracts the plugin context from gRPC metadata and
// attaches it to ctx.
func useServerPluginContext(ctx context.Context) (context.Context, error) {
	incoming := metadata.ExtractIncoming(ctx)

	requestID := incoming.Get(mdKeyRequestID)
	if requestID == "" {
		return ctx, nil
	}

	pc := &types.PluginContext{
		RequestID:   requestID,
		RequesterID: incoming.Get(mdKeyRequesterID),
	}

	connID := incoming.Get(mdKeyConnectionID)
	if connID != "" {
		conn := &types.Connection{ID: connID}
		if dataStr := incoming.Get(mdKeyConnectionData); dataStr != "" {
			var data map[string]any
			if err := json.Unmarshal([]byte(dataStr), &data); err != nil {
				return ctx, fmt.Errorf("failed to decode connection data: %w", err)
			}
			conn.Data = data
		}
		pc.Connection = conn
	}

	resourceKey := incoming.Get(mdKeyResourceKey)
	if resourceKey != "" {
		pc.ResourceContext = &types.ResourceContext{Key: resourceKey}
	}

	return types.WithPluginContext(ctx, pc), nil
}

// logContextError logs a metadata decode failure by class. The decoder's text
// can quote connection data, so it is written at Debug alone.
func logContextError(ctx context.Context, err error) {
	log := logging.Default()
	log.Error(ctx, "failed to extract plugin context", logging.String(obs.KeyErrorType, obs.ErrorType(err)))
	if log.Enabled(ctx, logging.LevelDebug) {
		log.Debug(ctx, "failed to extract plugin context (detail)", logging.Error(err))
	}
}

// UnaryPluginContext returns a unary server interceptor that extracts PluginContext
// from gRPC metadata and attaches it to the context.
func UnaryPluginContext() grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		_ *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		ctx, err := useServerPluginContext(ctx)
		if err != nil {
			logContextError(ctx, err)
		}
		return handler(ctx, req)
	}
}

// StreamPluginContext returns a stream server interceptor that extracts PluginContext
// from gRPC metadata and attaches it to the context.
func StreamPluginContext() grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		_ *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx, err := useServerPluginContext(ss.Context())
		if err != nil {
			logContextError(ss.Context(), err)
		}
		wrapped := &wrappedServerStream{ServerStream: ss, ctx: ctx}
		return handler(srv, wrapped)
	}
}

// wrappedServerStream wraps a grpc.ServerStream to override the context.
type wrappedServerStream struct {
	grpc.ServerStream

	ctx context.Context
}

func (w *wrappedServerStream) Context() context.Context {
	return w.ctx
}
