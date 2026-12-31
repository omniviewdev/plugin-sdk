package resourcev2

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"runtime/debug"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func (c *Controller[T]) routeContext(
	ctx context.Context,
	route AccessRoute,
) (context.Context, context.CancelFunc, error) {
	if route.Connection == "" {
		return nil, nil, NewError("INVALID_REQUEST", "An explicit connection route is required.")
	}
	return c.controllerContext(ctx)
}

// controllerContext derives a context that also ends when the controller closes.
// It refuses a closed controller and a context that already ended. The cancel
// function releases it and must be called.
func (c *Controller[T]) controllerContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil, nil, NewError("CANCELLED", "Provider is closed.")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	return ctx, func() { stop(); cancel() }, nil
}

func (c *Controller[T]) lease(ctx context.Context, route AccessRoute) (context.Context, *T, func(), error) {
	ctx, cancel, err := c.routeContext(ctx, route)
	if err != nil {
		return nil, nil, nil, err
	}
	if c.cfg.Lifecycle == nil {
		return ctx, nil, cancel, nil
	}
	if held, ok := ctx.Value(catalogSlotKey{}).(*clientSlot[T]); ok {
		c.mu.Lock()
		current := c.clients[route.Connection] == held && !held.stopping && held.ctx.Err() == nil
		if current {
			held.users.Add(1)
		}
		c.mu.Unlock()
		if !current {
			cancel()
			return nil, nil, nil, NewError("RESET_REQUIRED", "The admitted client generation has retired.")
		}
		stop := context.AfterFunc(held.ctx, cancel)
		return ctx, held.client, func() { stop(); cancel(); held.users.Done() }, nil
	}
	c.mu.Lock()
	s := c.clients[route.Connection]
	// While the client of before ends, a lease is refused as during a stop: its teardown may be the one that asks.
	if s == nil || s.stopping || s.replaces != nil {
		c.mu.Unlock()
		cancel()
		obs.Reject(ctx, lifecycleLogger(), "lease", "INVALID_REQUEST", "reason", "connection_not_started")
		return nil, nil, nil, NewError("INVALID_REQUEST", "Connection is not started.")
	}
	c.mu.Unlock()
	select {
	case <-s.ready:
	case <-ctx.Done():
		cancel()
		return nil, nil, nil, ctx.Err()
	}
	c.mu.Lock()
	if s.err != nil || s.stopping || c.closed || c.clients[route.Connection] != s {
		c.mu.Unlock()
		cancel()
		return nil, nil, nil, NewError("CANCELLED", "Connection is stopping or failed to start.")
	}
	s.users.Add(1)
	connection := cloneConnection(c.connections[route.Connection])
	c.mu.Unlock()
	stop := context.AfterFunc(s.ctx, cancel)
	session, _ := SessionFromContext(ctx)
	session.Connection = &connection
	ctx = WithSession(ctx, session)
	ctx = context.WithValue(ctx, catalogSlotKey{}, s)
	return ctx, s.client, func() { stop(); cancel(); s.users.Done() }, nil
}

// WithConnection holds an already-connected native client generation for
// utility work. Metadata is only a selector; the callback receives the actual
// configured profile. No probe, implicit start or default selection occurs.
// The callback and context are lease-bound: return before retiring this generation,
// and do not retain native work beyond the lease without explicit session cleanup.
// The supplied profile owns its mutable configuration; editing it changes no
// registry state. A nil callback is invalid; absent Lifecycle is UNSUPPORTED.
// Unknown profiles are NOT_FOUND and configured unstarted profiles are
// CONNECTION_ERROR. Callback success still fails if its lease context was canceled.
func (c *Controller[T]) WithConnection(
	ctx context.Context,
	route AccessRoute,
	fn func(context.Context, types.Connection) error,
) (err error) {
	var registration *Registration[T]
	defer c.guardContext(ctx, "with_connection", &registration, &err)
	if c.cfg.Lifecycle == nil {
		return NewError("UNSUPPORTED", "Connected utility context is unavailable.")
	}
	if fn == nil {
		return NewError("INVALID_REQUEST", "Utility callback is required.")
	}
	if _, err = c.connection(ctx, route.Connection); err != nil {
		return err
	}
	native, _, done, err := c.lease(ctx, route)
	if err != nil {
		if ErrorCode(err) == "INVALID_REQUEST" {
			return NewError("CONNECTION_ERROR", "Selected connection is not started.")
		}
		return err
	}
	defer done()
	session, _ := SessionFromContext(native)
	if session.Connection == nil {
		return NewError("INTERNAL", "Active client has no configured profile.")
	}
	err = fn(native, *session.Connection)
	if err == nil {
		err = native.Err()
	}
	return err
}

// WithClient holds an active client lease for discovery or provider-specific
// work. Stop and Close cancel the callback and wait before destroying its client.
// No implicit start, probe, default route, or resource authorization occurs.
// With no Lifecycle the callback receives nil; otherwise the selected generation
// must already be started. A nil callback is invalid. The client is borrowed only
// until callback return, and concurrent callbacks can share it. Honor the supplied
// context and never synchronously retire the same generation while holding its
// lease. A nil callback error does not suppress lease-context cancellation.
func (c *Controller[T]) WithClient(
	ctx context.Context,
	route AccessRoute,
	fn func(context.Context, *T) error,
) (err error) {
	var registration *Registration[T]
	defer c.guardContext(ctx, "with_client", &registration, &err)
	ctx, client, done, err := c.lease(ctx, route)
	if err != nil {
		return err
	}
	defer done()
	if fn == nil {
		return NewError("INVALID_REQUEST", "Client callback is required.")
	}
	err = fn(ctx, client)
	if err == nil {
		err = ctx.Err()
	}
	return err
}

func (c *Controller[T]) requireLifecycle() error {
	if c.cfg.Lifecycle == nil {
		return NewError("UNSUPPORTED", "Provider does not own connection lifecycle.")
	}
	return nil
}

// connection returns an immutable controller-owned value for internal use only.
func (c *Controller[T]) connection(ctx context.Context, id string) (types.Connection, error) {
	if err := c.requireLifecycle(); err != nil {
		return types.Connection{}, err
	}
	if id == "" {
		return types.Connection{}, NewError("INVALID_REQUEST", "An explicit connection ID is required.")
	}
	if err := ctx.Err(); err != nil {
		return types.Connection{}, c.classify(nil, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return types.Connection{}, NewError("CANCELLED", "Provider is closed.")
	}
	connection, ok := c.connections[id]
	if !ok {
		return types.Connection{}, NewError("NOT_FOUND", "Connection was not loaded.")
	}
	return connection, nil
}

func (c *Controller[T]) startClient(spanCtx context.Context, s *clientSlot[T]) {
	span := trace.SpanFromContext(spanCtx)
	defer close(s.ready)
	defer func() {
		if recovered := recover(); recovered != nil {
			s.err = NewError("INTERNAL", "Connection start handler panicked.")
			span.AddEvent("panic_recovered", trace.WithAttributes(attribute.String("panic_type", fmt.Sprintf("%T", recovered))))
			lifecycleLogger().Errorw(spanCtx, "connection start handler panicked", "panic_type", fmt.Sprintf("%T", recovered))
			lifecycleLogger().Debugw(
				spanCtx, "connection start handler panicked",
				"connection_id", s.connection.ID, "stack", string(debug.Stack()),
			)
		}
		if s.err != nil {
			c.mu.Lock()
			failed := false
			if c.clients[s.connection.ID] == s && !s.stopping && !c.changing[s.connection.ID] && s.ctx.Err() == nil {
				c.failedStarts[s.connection.ID] = true
				failed = true
			}
			c.mu.Unlock()
			if failed {
				lifecycleLogger().Warnw(spanCtx, "connection start failed", "error_code", obs.ErrorCode(s.err, ErrorCode(s.err)))
				lifecycleLogger().Debugw(spanCtx, "connection start failed", "connection_id", s.connection.ID)
			}
		}
	}()
	if old := s.replaces; old != nil {
		// As at a stop, and whole before the new client is asked for. stopSlot logs what fails: the client is gone
		// either way, so the start goes on. Who stops s meanwhile waits for that teardown, and is told of the failure.
		span.AddEvent("retire_replaced_client")
		err := c.stopSlot(old)
		c.mu.Lock()
		s.replaces = nil
		if s.stopping {
			s.retireErr = err
		}
		c.mu.Unlock()
	}
	// A stop can have come meanwhile. No client is made for it.
	if s.err = s.ctx.Err(); s.err != nil {
		return
	}
	connection := cloneConnection(s.connection)
	timeout := c.acquisitionTimeout(s.ctx)
	session, _ := SessionFromContext(s.ctx)
	session.Connection = &connection
	ctx := newAcquisitionContext(WithSession(s.ctx, session), timeout, cancelGrace)
	results := make(chan acquisitionResult[T], 1)
	go c.acquire(spanCtx, s, ctx, connection, results)
	select {
	case result := <-results:
		s.client, s.err = result.client, result.err
	case <-ctx.abandoned:
		// The acquisition is abandoned: its late result, if any, is destroyed by
		// acquire. Nothing it produces can reach this slot.
		var event string
		event, s.err = ctx.abandonment()
		span.AddEvent(event)
	}
}

// StartConnection starts one configured profile or joins its in-flight startup.
// A start that carries a person's answer (AcceptedTarget) joins only the client
// or startup of a start that carried that very answer: any other is first retired
// whole, as StopConnection does it, and then CreateClient gets the answer. No
// acquisition timeout bounds that retirement, as none bounds a stop.
// The creator's cancellation cancels startup until construction completes;
// cancellation of another waiter only ends that wait. Accepted generations then
// outlive the initiating request. CreateClient and OnStart must both succeed
// before CONNECTED, which reports lifecycle registration, not network health.
// They must also finish within the acquisition timeout (default 60 seconds; see
// ConnectionAcquisitionTimeoutSetting); otherwise the start fails with TIMEOUT,
// the slot is freed and waiters are released. A start whose generation is
// canceled (the creator cancels, or StopConnection, reconfiguration or Close
// runs) is released the same way once its callbacks have had a moment to return.
// A canceled start that is still retiring the client of before is released only
// when that client has ended.
// See Lifecycle for callbacks that ignore their context.
//
// Failure drains and destroys any returned client and retains only safe FAILED
// status. A later explicit call retries with a fresh generation. Unknown IDs are
// NOT_FOUND; lifecycle-less controllers return UNSUPPORTED. Calls may overlap
// readiness inspection, but callbacks must not wait on their own pending start.
func (c *Controller[T]) StartConnection(ctx context.Context, id string) (status types.ConnectionStatus, err error) {
	ctx, span, finish := lifecycleStart(ctx, "start")
	defer func() { finish(err) }()
	var r *Registration[T]
	defer c.guardContext(ctx, "start_connection", &r, &err)
	_, err = c.connection(ctx, id)
	if err != nil {
		return status, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return status, NewError("CANCELLED", "Provider is closed.")
	}
	if c.changing[id] {
		c.mu.Unlock()
		return status, NewError("CANCELLED", "Connection configuration is changing.")
	}
	connection, exists := c.connections[id]
	if !exists {
		c.mu.Unlock()
		return status, NewError("NOT_FOUND", "Connection was removed.")
	}
	s, created, slotErr := c.startSlotLocked(ctx, connection)
	if slotErr != nil {
		c.mu.Unlock()
		return status, slotErr
	}
	c.mu.Unlock()
	if created {
		generation := lifecycleGenerations.Add(1)
		span.SetAttributes(attribute.Int64("generation", int64(generation)))
		stop := context.AfterFunc(ctx, s.cancel)
		c.startClient(ctx, s)
		stop()
	} else {
		span.AddEvent("joined_inflight_start")
	}
	select {
	case <-s.ready:
	case <-ctx.Done():
		if created {
			cleanupErr := c.stopSlot(s)
			return status, errors.Join(ctx.Err(), cleanupErr)
		}
		return status, ctx.Err()
	}
	if s.err != nil {
		cleanupErr := c.stopSlot(s)
		return status, errors.Join(s.err, cleanupErr)
	}
	if clientErr := s.ctx.Err(); clientErr != nil {
		cleanupErr := c.stopSlot(s)
		return status, errors.Join(clientErr, cleanupErr)
	}
	c.mu.Lock()
	stopping := s.stopping || c.closed
	if !stopping {
		c.metadataAdmitLocked(s)
	}
	c.mu.Unlock()
	if stopping {
		return status, NewError("CANCELLED", "Connection is stopping.")
	}
	connection = cloneConnection(connection)
	lifecycleLogger().Infow(ctx, "connection started", "connection_id", id)
	return c.placed(ctx, types.ConnectionStatus{
		Connection: &connection, Status: types.ConnectionStatusConnected, ClientID: s.id,
	}), nil
}

// startSlotLocked publishes one pending generation under mu, or answers the one
// to join. stopSlot owns its cancellation and teardown; only the creator attaches
// startup request cancellation.
//
// A client that was made without the answer a start carries may reach the system
// from before it, so it is not joined: it is canceled here, and the new
// generation takes its place at once, so that later starts join that one. Its
// startClient ends the old one first. A generation of the same answer that was
// canceled is not joined either: the start that carries it was not.
func (c *Controller[T]) startSlotLocked(
	ctx context.Context,
	connection types.Connection,
) (*clientSlot[T], bool, error) {
	accepted, _ := AcceptedTarget(ctx)
	old := c.clients[connection.ID]
	if old != nil && (accepted == "" || accepted == old.accepted && old.ctx.Err() == nil) {
		return old, false, nil
	}
	nonce, err := newCatalogNonce()
	if err != nil {
		return nil, false, err
	}
	if old != nil {
		c.metadataStopLocked(old)
		old.stopping = true
		old.cancel()
	}
	s := &clientSlot[T]{
		connection: connection, ready: make(chan struct{}), catalogNonce: nonce, id: rand.Text(),
		accepted: accepted, replaces: old,
	}
	//nolint:gosec // G118: stopSlot cancels and drains the owned generation.
	s.ctx, s.cancel = context.WithCancel(c.ctx)
	session, _ := SessionFromContext(ctx)
	session.Connection = nil
	s.ctx = WithSession(s.ctx, session)
	if c.credentials != nil {
		s.credentials = c.credentials.SnapshotCredentialSources(s.ctx, connection.ID)
	}
	c.clients[connection.ID] = s
	delete(c.failedStarts, connection.ID)
	return s, true, nil
}

func lifecycleCall(fn func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = NewError("INTERNAL", "Connection teardown handler panicked.")
		}
	}()
	return fn()
}

func (c *Controller[T]) stopSlot(s *clientSlot[T]) error {
	c.mu.Lock()
	c.metadataStopLocked(s)
	s.stopping = true
	s.cancel()
	c.mu.Unlock()
	s.destroy.Do(func() {
		<-s.ready
		s.users.Wait()
		defer func() { s.destroyErr = errors.Join(s.retireErr, s.destroyErr) }()
		_, span, finish := lifecycleStart(context.WithoutCancel(s.ctx), "destroy")
		defer func() { finish(s.destroyErr) }()
		if s.client != nil {
			// Cleanup must not inherit the canceled client context.
			ctx := context.WithoutCancel(s.ctx)
			connection := cloneConnection(s.connection)
			session, _ := SessionFromContext(ctx)
			session.Connection = &connection
			ctx = WithSession(ctx, session)
			if c.cfg.Lifecycle.OnStop != nil {
				span.AddEvent("on_stop")
				s.destroyErr = lifecycleCall(func() error { return c.cfg.Lifecycle.OnStop(ctx, connection, s.client) })
			}
			span.AddEvent("destroy_client")
			s.destroyErr = errors.Join(
				s.destroyErr,
				lifecycleCall(func() error { return c.cfg.Lifecycle.DestroyClient(ctx, s.client) }),
			)
			if s.destroyErr != nil {
				lifecycleLogger().Warnw(ctx, "connection teardown failed", "error_code", ErrorCode(s.destroyErr))
				lifecycleLogger().Debugw(ctx, "connection teardown failed", "connection_id", s.connection.ID)
			}
		}
		c.mu.Lock()
		if c.clients[s.connection.ID] == s {
			delete(c.clients, s.connection.ID)
		}
		c.mu.Unlock()
	})
	return s.destroyErr
}

// StopConnection cancels a configured profile's generation, stops advisory sources,
// waits for startup and leases, then runs teardown. The profile remains configured;
// an already-stopped profile succeeds and clears retained startup failure status.
// Unknown IDs are NOT_FOUND. The returned profile is an independent snapshot.
//
// After retirement begins, caller cancellation does not skip draining or cleanup.
// This can block on callbacks that ignore cancellation; never call synchronously
// from work holding this generation's lease or from its lifecycle callbacks. A
// pending start is the exception: its callbacks are abandoned after one second if
// they ignore the cancellation (see Lifecycle), so waiting for startup is bounded.
func (c *Controller[T]) StopConnection(ctx context.Context, id string) (connection types.Connection, err error) {
	ctx, _, finish := lifecycleStart(ctx, "stop")
	defer func() { finish(err) }()
	var r *Registration[T]
	defer c.guardContext(ctx, "stop_connection", &r, &err)
	connection, err = c.GetConnection(ctx, id)
	if err != nil {
		return connection, err
	}
	c.mu.Lock()
	s := c.clients[id]
	delete(c.failedStarts, id)
	if s != nil {
		c.metadataStopLocked(s)
		s.stopping = true
		s.cancel()
	}
	c.mu.Unlock()
	if s == nil {
		return connection, nil
	}
	err = c.stopSlot(s)
	if err == nil {
		lifecycleLogger().Infow(ctx, "connection stopped", "connection_id", id)
	}
	return connection, err
}

// GetConnectionStatus snapshots the sole configured-client registry without
// starting, waiting, probing or performing catalog/resource work. CONNECTED
// means registration only, not network health or resource-source readiness.
// Configured unstarted profiles are DISCONNECTED, construction is PENDING, and
// failed startup remains FAILED until retry, stop, or meaningful replacement.
// Unknown IDs are NOT_FOUND; returned connection configuration is independently
// owned. This is a local readiness snapshot, not a lease or permission grant.
func (c *Controller[T]) GetConnectionStatus(ctx context.Context, id string) (types.ConnectionStatus, error) {
	if err := c.requireLifecycle(); err != nil {
		return types.ConnectionStatus{}, err
	}
	if id == "" {
		return types.ConnectionStatus{}, NewError("INVALID_REQUEST", "An explicit connection ID is required.")
	}
	if err := ctx.Err(); err != nil {
		return types.ConnectionStatus{}, c.classify(nil, err)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return types.ConnectionStatus{}, NewError("CANCELLED", "Provider is closed.")
	}
	connection, exists := c.connections[id]
	if !exists {
		c.mu.Unlock()
		return types.ConnectionStatus{}, NewError("NOT_FOUND", "Connection was not loaded.")
	}
	state, clientID := types.ConnectionStatusDisconnected, ""
	if c.failedStarts[id] {
		state = types.ConnectionStatusFailed
	}
	slot := c.clients[id]
	if !c.failedStarts[id] && slot != nil && !slot.stopping && !c.changing[id] && slot.ctx.Err() == nil {
		select {
		case <-slot.ready:
			if slot.err == nil {
				state, clientID = types.ConnectionStatusConnected, slot.id
			} else {
				state = types.ConnectionStatusFailed
			}
		default:
			state = types.ConnectionStatusPending
		}
	}
	c.mu.Unlock()
	owned := cloneConnection(connection)
	status := types.ConnectionStatus{Connection: &owned, Status: state, ClientID: clientID}
	if c.cfg.reaches() { // This call asks nobody.
		status.PlaceState = types.PlaceNotKnown
	}
	return status, nil
}

// CheckConnection optionally probes a configured profile under an active lease.
// An unstarted profile returns DISCONNECTED without starting it. A nil lifecycle
// CheckConnection callback reports CONNECTED registration without probing network
// health. A supplied callback must return the selected profile's ID; its returned
// profile is copied before exposure. Unknown IDs are NOT_FOUND.
// Cancellation includes the caller and generation; callbacks must honor it.
func (c *Controller[T]) CheckConnection(ctx context.Context, id string) (status types.ConnectionStatus, err error) {
	var r *Registration[T]
	defer c.guardContext(ctx, "check_connection", &r, &err)
	connection, err := c.connection(ctx, id)
	if err != nil {
		return status, err
	}
	c.mu.Lock()
	s := c.clients[id]
	c.mu.Unlock()
	if s == nil {
		connection = cloneConnection(connection)
		return c.placed(ctx, types.ConnectionStatus{Connection: &connection, Status: types.ConnectionStatusDisconnected}), nil
	}
	ctx, client, done, err := c.lease(ctx, AccessRoute{Connection: id})
	if err != nil {
		return status, err
	}
	defer done()
	session, _ := SessionFromContext(ctx)
	connection = *session.Connection
	// The leased client is the one that is checked: s may have retired since.
	held, _ := ctx.Value(catalogSlotKey{}).(*clientSlot[T])
	if c.cfg.Lifecycle.CheckConnection == nil {
		return c.placed(ctx, types.ConnectionStatus{
			Connection: &connection, Status: types.ConnectionStatusConnected, ClientID: held.id,
		}), nil
	}
	status, err = c.cfg.Lifecycle.CheckConnection(ctx, connection, client)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && (status.Connection == nil || status.Connection.ID != id) {
		err = NewError("INTERNAL", "Connection check changed the requested connection.")
	}
	if status.Connection != nil {
		owned := cloneConnection(*status.Connection)
		owned.FormerIDs = claimOf(owned.ID, owned.FormerIDs)
		status.Connection = &owned
	}
	status.ClientID = held.id
	status.Place, status.PlaceState = "", ""
	if err == nil {
		status = c.placed(ctx, status)
	}
	return status, err
}

// Close permanently rejects new work, cancels generations and advisory sources,
// drains leases, and destroys clients. Repeated and concurrent calls return the
// same accumulated teardown error. Close has no timeout: callbacks must observe
// cancellation and cleanup must terminate. Never call it synchronously from a
// leased callback or lifecycle callback whose completion Close must await. A
// pending start whose callbacks ignore the cancellation is abandoned after one
// second; Close does not wait for them, and the client they return later is torn
// down after Close has returned (see Lifecycle).
func (c *Controller[T]) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.cancel()
		if c.credentials != nil {
			for id := range c.connections {
				c.credentials.RetireCredentialSources(id)
			}
		}
		slots := make([]*clientSlot[T], 0, len(c.clients))
		for _, s := range c.clients {
			c.metadataStopLocked(s)
			s.stopping = true
			s.cancel()
			slots = append(slots, s)
		}
		c.mu.Unlock()
		for _, s := range slots {
			c.closeErr = errors.Join(c.closeErr, c.stopSlot(s))
		}
		c.closeErr = c.classify(nil, c.closeErr)
	})
	return c.closeErr
}
