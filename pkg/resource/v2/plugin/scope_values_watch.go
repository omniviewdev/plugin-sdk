package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime/debug"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

var _ resourcev2.ScopeValuesWatcher = (*Client)(nil)

// scopeValuesStreamIndex is WatchScopeValues in the generated ResourceAncillary service descriptor.
const scopeValuesStreamIndex = 3

// watchScopeValuesHandler opens a provider's scope value watch for one route and
// dimension and relays its signals. It admits the request as the unary
// ScopeValues does, then sends one frame whenever the provider has called changed
// since the last frame: the provider is never blocked by a slow reader, and a burst
// of changes is one frame. The frame carries no values, so ScopeValues stays the
// one source of truth.
func watchScopeValuesHandler(srv any, stream grpc.ServerStream) error {
	s, ok := srv.(*ancillaryServer)
	if !ok {
		return rpcError(invalid("invalid ancillary server"))
	}
	r := &resourcepb.AncillaryRequest{}
	e := &envelope{message: r}
	if err := stream.RecvMsg(e); err != nil {
		obs.Reject(stream.Context(), logging.Default(), "watch_scope_values", "INVALID_REQUEST", "reason", "malformed_request")
		return rpcError(invalid("malformed scope values stream request"))
	}
	if e.err != nil {
		return rpcError(e.err)
	}
	if r.GetVersion() != contract.ResourceWire {
		obs.Reject(stream.Context(), logging.Default(), "watch_scope_values", "UNSUPPORTED", "reason", "wire_version")
		return rpcError(unsupported("unsupported stream wire version"))
	}
	if r.Operation != ancillaryWatchScopeValues {
		obs.Reject(stream.Context(), logging.Default(), "watch_scope_values", "INVALID_REQUEST", "reason", "unexpected_operation")
		return rpcError(invalid("unexpected scope values stream operation"))
	}
	base, err := streamContext(stream, s)
	if err != nil {
		return rpcError(err)
	}
	if fenceErr := s.owner.checkAncillaryCatalogs(base, r); fenceErr != nil {
		return rpcErrorContext(base, "watch_scope_values", s.owner.classify(fenceErr))
	}
	route, err := resourcev2.FromProtoAccessRoute(r.Route)
	if err != nil {
		return rpcError(err)
	}
	if route.Connection == "" || r.Type == "" {
		obs.Reject(base, logging.Default(), "watch_scope_values", "INVALID_REQUEST", "reason", "missing_target")
		return rpcError(invalid("missing scope discovery target"))
	}
	p, ok := s.owner.impl.(resourcev2.ScopeValuesWatcher)
	if !ok {
		obs.Reject(base, logging.Default(), "watch_scope_values", "UNSUPPORTED", "reason", "watch_unavailable")
		return rpcError(unsupported("scope value watch unsupported"))
	}
	features, err := resourcev2.DetectFeatures(base, s.owner.impl)
	if err != nil {
		return rpcErrorContext(base, "watch_scope_values", s.owner.classify(err))
	}
	if !features.Has(resourcev2.FeatureScopeValuesWatch) {
		obs.Reject(base, logging.Default(), "watch_scope_values", "UNSUPPORTED", "reason", "watch_not_advertised")
		return rpcError(unsupported("scope value watch unsupported"))
	}
	closeStream := obs.StreamOpened("watch_scope_values")
	defer closeStream()
	ctx, cancel := context.WithCancel(base)
	changed := make(chan struct{}, 1)
	signal := func() {
		select {
		case changed <- struct{}{}:
		default: // a signal is already pending, and the host reads after it
		}
	}
	done := make(chan error, 1)
	go func() { done <- runScopeValuesWatch(ctx, p, route, r.Type, signal) }()

	send := func(struct{}) error {
		return sendResource(stream, &resourcepb.ScopeValuesStreamEvent{Version: contract.ResourceWire})
	}
	finish := func(err error) error {
		wireErr := rpcErrorContext(ctx, "watch_scope_values", s.owner.classify(err))
		logging.Default().Debugw(ctx, "watch scope values relay finished", "operation", "watch_scope_values", "error_code", obs.ErrorCode(err, resourcev2.ErrorCode(err)))
		return wireErr
	}
	return relayAncillaryEvents(ctx, cancel, changed, done, send, finish, "scope values")
}

// runScopeValuesWatch runs the provider's watch and ends it with INTERNAL if it
// panics. The watch runs on a goroutine of its own, which no stream interceptor
// covers: a panic there would end the plugin process, and every connection it
// serves with it. As for every provider panic the SDK recovers, only the Go type of
// the panic and the stack are logged, because the panic value may carry provider
// data, and what the host is told is fixed text.
func runScopeValuesWatch(
	ctx context.Context,
	p resourcev2.ScopeValuesWatcher,
	route resourcev2.AccessRoute,
	dimension string,
	changed func(),
) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			panicType := fmt.Sprintf("%T", recovered)
			logging.Default().Errorw(ctx, "provider handler panicked",
				"operation", "watch_scope_values",
				"panic_type", panicType,
				"stack", string(debug.Stack()),
			)
			trace.SpanFromContext(ctx).AddEvent("panic_recovered", trace.WithAttributes(
				attribute.String("operation", "watch_scope_values"),
				attribute.String("panic_type", panicType),
			))
			err = resourcev2.NewError("INTERNAL", "scope value watch failed")
		}
	}()
	return p.WatchScopeValues(ctx, route, dimension, changed)
}

// WatchScopeValues forwards the provider's change signals for one dimension on
// the route until the stream completes or ctx ends. It admits the watch as
// ScopeValues is admitted: the caller's accepted catalog observation fences it.
// changed runs on the calling goroutine, one call at a time, while the stream is
// not read: it must not block, and it should hand the work to the host's own
// goroutine. Signals carry no values; read ScopeValues after each. Negotiate
// FeatureScopeValuesWatch first. A watch that ends because ctx did returns ctx's
// error. A plugin that does not serve the watch answers UNSUPPORTED, one whose
// provider panicked answers INTERNAL, and one that ended the watch on its own makes
// this return nil.
func (c *Client) WatchScopeValues(
	ctx context.Context,
	route resourcev2.AccessRoute,
	dimension string,
	changed func(),
) error {
	if changed == nil {
		return invalid("missing scope values callback")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := ancillaryRoute(route)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s, err := c.openStream(
		ctx,
		scopeValuesStreamIndex,
		resourcepb.ResourceAncillary_WatchScopeValues_FullMethodName,
		&resourcepb.AncillaryRequest{
			Version: contract.ResourceWire, Operation: ancillaryWatchScopeValues, Route: p, Type: dimension,
		},
	)
	if err != nil {
		return scopeWatchEnd(ctx, err)
	}
	for {
		event := &resourcepb.ScopeValuesStreamEvent{}
		e := &envelope{message: event}
		if err = s.RecvMsg(e); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return scopeWatchEnd(ctx, domainError(err))
		}
		if e.err != nil {
			return e.err
		}
		if event.GetVersion() != contract.ResourceWire {
			return unsupported("unsupported stream response version")
		}
		changed()
	}
}

// scopeWatchEnd reports how a watch that failed ended. One that ends because its
// caller's context did reports that context's error, as ScopeValuesWatcher promises,
// and not the transport's status for it. A plugin that serves no scope watch is
// UNSUPPORTED, whether it is built on this SDK and implements none, or predates the
// stream and answers that it has no such method.
func scopeWatchEnd(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var typed *resourcev2.ResourceOperationError
	if !errors.As(err, &typed) && status.Code(err) == codes.Unimplemented {
		return unsupported("scope value watch unsupported")
	}
	return err
}
