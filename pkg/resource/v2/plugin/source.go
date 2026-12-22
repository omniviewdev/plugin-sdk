package plugin

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

var sourceSendStallTimeout = 5 * time.Second

const sourceCatalogCheckTimeout = 5 * time.Second

type sourceServer struct {
	resourcepb.UnimplementedResourceSourcesServer
	owner *server
}

type sourceDelivery struct {
	frame    *resourcepb.SourceFrame
	ack      chan error
	terminal bool
}

type sourceEmitter struct {
	mu               sync.Mutex
	ctx              context.Context
	request          resourcev2.SourceOpenRequest
	owner            *server
	descriptor       resourcev2.ResourceType
	nextCatalogCheck time.Time
	tracker          *resourcev2.SourcePhaseTracker
	queue            chan sourceDelivery
	stalled          chan struct{}
	sequence         uint64
	ended, terminal  bool
	derivedDropped   bool
}

func sourceCatalog(
	ctx context.Context, provider resourcev2.Provider, target resourcev2.ReadTarget,
) (resourcev2.Catalog, error) {
	request := resourcev2.CatalogRequest{Route: target.Route}
	if client, ok := provider.(*Client); ok {
		return client.readCatalog(ctx, request, target.Type)
	}
	return provider.Catalog(ctx, request)
}

func sourceAdmission(ctx context.Context, p resourcev2.Provider, r resourcev2.SourceOpenRequest) (resourcev2.ResourceType, error) {
	features, err := resourcev2.DetectFeatures(ctx, p)
	if err != nil {
		return resourcev2.ResourceType{}, err
	}
	// A point read is admitted by the type's read by ID (AdmitPointRead below), so a
	// plugin that only reads by ID serves one without stating source sessions.
	if r.Point == nil && !features.Has(resourcev2.FeatureSourceSessions) {
		obs.Reject(ctx, logging.Default(), "open_source", "UNSUPPORTED", "reason", "source_sessions_unsupported")
		return resourcev2.ResourceType{}, unsupported("source sessions unsupported")
	}
	catalog, err := sourceCatalog(ctx, p, r.Target)
	if err != nil {
		return resourcev2.ResourceType{}, err
	}
	if err := resourcev2.CheckCatalogRevisionForRoute(ctx, catalog, r.Target.Route); err != nil {
		return resourcev2.ResourceType{}, err
	}
	if _, err := resourcev2.CatalogBindingEpoch(catalog.Revision); err != nil {
		return resourcev2.ResourceType{}, err
	}
	if r.Point != nil {
		// A point read is admitted by its read by ID, whoever implements the source.
		typ, pointErr := resourcev2.AdmitPointRead(catalog, r)
		if pointErr != nil {
			return resourcev2.ResourceType{}, pointErr
		}
		return sourceBinding(ctx, typ, r)
	}
	var acquisition any = resourcev2.EnumerateRequest{Target: r.Target}
	var native *resourcev2.NativeQueryRequest
	if r.Mode == resourcev2.SourceModeSnapshotAndUpdates {
		acquisition = r.Target
	} else if r.Acquisition.Kind == resourcev2.SourceAcquisitionNativeQuery {
		native = &resourcev2.NativeQueryRequest{Target: r.Target, Language: r.Acquisition.Language, Query: *r.Acquisition.Query}
		acquisition = *native
	}
	typ, err := resourcev2.AdmitCatalogOperation(catalog, acquisition)
	if err != nil {
		return resourcev2.ResourceType{}, err
	}
	if native != nil {
		if err := resourcev2.ValidateNativeQueryInput(typ, *native); err != nil {
			return resourcev2.ResourceType{}, err
		}
	}
	return sourceBinding(ctx, typ, r)
}

// providerSourceRequest copies what a provider could change of an open: the
// target's scope and the point.
func providerSourceRequest(r resourcev2.SourceOpenRequest) resourcev2.SourceOpenRequest {
	scope := make(resourcev2.QueryScope, len(r.Target.Scope))
	for i, constraint := range r.Target.Scope {
		if constraint.Values != nil {
			values := slices.Clone(*constraint.Values)
			constraint.Values = &values
		}
		scope[i] = constraint
	}
	r.Target.Scope = scope
	if r.Point != nil {
		point := *r.Point
		point.Scope = slices.Clone(point.Scope)
		r.Point = &point
	}
	return r
}

// pointFailure keeps the code of a point read's failure and drops its text: a
// provider's words can name another record.
func pointFailure(r resourcev2.SourceOpenRequest, err error) error {
	if r.Point == nil || err == nil {
		return err
	}
	return resourcev2.NewError(resourcev2.ErrorCode(err), "point read failed")
}

// sourceBinding returns typ when it still declares the open's representation.
func sourceBinding(
	ctx context.Context, typ resourcev2.ResourceType, r resourcev2.SourceOpenRequest,
) (resourcev2.ResourceType, error) {
	for _, candidate := range typ.Representations {
		if candidate.ID == r.Target.Representation && candidate == r.Binding.Representation {
			return typ, nil
		}
	}
	obs.Reject(ctx, logging.Default(), "open_source", "RESET_REQUIRED", "reason", "binding_changed")
	return resourcev2.ResourceType{}, resourcev2.NewError("RESET_REQUIRED", "source binding changed")
}

// sourceCatalogCheck bounds one periodic fence without cancelling the source.
// Providers must honor cancellation; the deadline does not preempt in-process code.
func sourceCatalogCheck(ctx context.Context, provider resourcev2.Provider, request resourcev2.SourceOpenRequest, descriptor resourcev2.ResourceType) error {
	ctx, cancel := context.WithTimeout(ctx, sourceCatalogCheckTimeout)
	defer cancel()
	catalog, err := sourceCatalog(ctx, provider, request.Target)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// A peer can report its own deadline before this context's timer has set
		// ctx.Err(). The caller's cancellation was checked above and still wins; a
		// provider classification is never reclassified.
		var typed *resourcev2.ResourceOperationError
		if !errors.As(err, &typed) && status.Code(err) == codes.DeadlineExceeded {
			return context.DeadlineExceeded
		}
		return err
	}
	return resourcev2.CheckSourceCatalog(ctx, catalog, request, descriptor)
}

func registerSources(s *grpc.Server, owner *server) {
	desc := resourcepb.ResourceSources_ServiceDesc
	desc.Streams = append([]grpc.StreamDesc(nil), desc.Streams...)
	desc.Streams[0].Handler = sourceOpenHandler
	s.RegisterService(&desc, &sourceServer{owner: owner})
}

func sourceOpenHandler(srv any, stream grpc.ServerStream) (handlerErr error) {
	s, ok := srv.(*sourceServer)
	if !ok {
		return status.Error(codes.Internal, "resource source server unavailable")
	}
	p := &resourcepb.SourceOpenRequest{}
	env := &envelope{message: p}
	if err := stream.RecvMsg(env); err != nil {
		return err
	}
	if env.err != nil {
		return rpcError(env.err)
	}
	if p.GetVersion() != contract.ResourceWire {
		return rpcError(unsupported("unsupported source wire version"))
	}
	r, err := resourcev2.FromProtoSourceOpenRequest(p)
	if err != nil {
		return rpcError(err)
	}
	ctx, err := incomingSession(stream.Context(), s.owner.settings)
	if err != nil {
		return rpcError(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	closeSource := obs.StreamOpened("source")
	openedAt := time.Now()
	defer func() {
		closeSource()
		logging.Default().Debugw(ctx, "source stream closed", "source_id", r.SessionID, "grpc_code", status.Code(handlerErr).String(), "duration_ms", time.Since(openedAt).Milliseconds())
	}()
	queue := make(chan sourceDelivery, 1)
	stalled := make(chan struct{})
	e := &sourceEmitter{ctx: ctx, request: r, owner: s.owner, queue: queue, stalled: stalled, nextCatalogCheck: time.Now().Add(time.Second)}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		descriptor, err := sourceAdmission(ctx, s.owner.impl, r)
		e.tracker = resourcev2.NewCatalogBoundSourcePhaseTracker(r, descriptor)
		e.descriptor = descriptor
		if err == nil {
			provider, ok := s.owner.impl.(resourcev2.SourceProvider)
			if !ok {
				err = unsupported("source sessions unsupported")
			} else {
				// The provider gets its own copy: the admitted request, which the
				// filter and tracker hold, stays private and unchanged.
				err = provider.OpenSource(ctx, providerSourceRequest(r), e)
			}
		}
		if ctx.Err() != nil {
			// Expected: the stream was torn down by the peer or the handler; nothing left to report.
			return
		}
		if err == nil {
			e.mu.Lock()
			ended, terminal := e.ended, e.terminal
			e.mu.Unlock()
			if terminal {
				return
			}
			if ended {
				if resetErr := e.Reset(ctx, resourcev2.SourceResetSourceInvalidated, "source ended"); resetErr != nil {
					logging.Default().Debugw(ctx, "source reset frame not delivered", "source_id", r.SessionID, "error_code", obs.ErrorCode(resetErr, resourcev2.ErrorCode(resetErr)))
				}
				return
			}
			err = resourcev2.NewError("INTERNAL", "source ended before snapshot boundary")
		} else {
			err = s.owner.classify(err)
		}
		e.mu.Lock()
		begun := e.sequence != 0
		e.mu.Unlock()
		if !begun {
			done <- rpcErrorContext(ctx, "source_open", pointFailure(r, err))
			return
		}
		if failureErr := e.failure(ctx, err); failureErr != nil {
			logging.Default().Debugw(ctx, "source failure frame not delivered", "source_id", r.SessionID, "error_code", obs.ErrorCode(failureErr, resourcev2.ErrorCode(failureErr)))
		}
	}()
	frames := make(chan *resourcepb.SourceFrame)
	sent := make(chan error, 1)
	go func() {
		for {
			select {
			case frame := <-frames:
				sent <- stream.SendMsg(frame)
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case d := <-queue:
			select {
			case frames <- d.frame:
			case <-ctx.Done():
				return ctx.Err()
			}
			timer := time.NewTimer(sourceSendStallTimeout)
			select {
			case err := <-sent:
				if !timer.Stop() {
					<-timer.C
				}
				d.ack <- err
				if err == nil && d.terminal {
					cancel()
					return nil
				}
				if err != nil {
					cancel()
					return err
				}
			case <-timer.C:
				close(stalled)
				cancel()
				d.ack <- limited("source host stalled")
				// Returning lets gRPC terminate the RPC and unblock SendMsg.
				logging.Default().Warnw(ctx, "source host stalled", "source_id", r.SessionID, "timeout_ms", sourceSendStallTimeout.Milliseconds(), "error_code", "RESOURCE_LIMIT")
				return rpcError(limited("source host stalled"))
			case <-stream.Context().Done():
				if !timer.Stop() {
					<-timer.C
				}
				cancel()
				d.ack <- stream.Context().Err()
				return stream.Context().Err()
			}
		case err := <-done:
			return err
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}

func (e *sourceEmitter) send(ctx context.Context, f resourcev2.SourceFrame) error {
	if err := e.ctx.Err(); err != nil {
		select {
		case <-e.stalled:
			return limited("source host stalled")
		default:
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.SessionID, f.Generation, f.Sequence = e.request.SessionID, e.request.Generation, e.sequence+1
	if f.Changes != nil {
		if !announcesDerivedFacts(e.ctx) {
			changes := *f.Changes
			changes.Changes = changesWithoutDerived(changes.Changes)
			f.Changes = &changes
		} else if admitted, dropped := e.admitChangesDerived(ctx, f.Changes.Changes); dropped {
			changes := *f.Changes
			changes.Changes = admitted
			f.Changes = &changes
		}
	}
	p, err := e.encodeFrame(f)
	if err != nil && f.Changes != nil && changesCarryDerived(f.Changes.Changes) {
		changes := *f.Changes
		changes.Changes = changesWithoutDerived(changes.Changes)
		base := f
		base.Changes = &changes
		if encoded, baseErr := e.encodeFrame(base); baseErr == nil {
			// Derived facts never fail a source: send the changes without them.
			e.logDerivedDrop(ctx, err)
			f, p, err = base, encoded, nil
		}
	}
	if err != nil {
		return err
	}
	return e.sendEncoded(f, p)
}

// encodeFrame encodes f, holding a changes frame to the session's frame byte
// and wire budgets.
func (e *sourceEmitter) encodeFrame(f resourcev2.SourceFrame) (*resourcepb.SourceFrame, error) {
	if f.Changes != nil {
		size, err := resourcev2.SourceChangesWireSize(*f.Changes)
		if err != nil {
			if resourcev2.ErrorCode(err) == "RESOURCE_LIMIT" {
				return nil, limited("source changes exceed frame limit")
			}
			return nil, resourcev2.NewError("PROVIDER_ERROR", "invalid source frame")
		}
		header := &resourcepb.SourceFrame{
			Version: contract.ResourceWire, SessionId: f.SessionID, Generation: f.Generation, Sequence: f.Sequence,
		}
		if proto.Size(header)+protowire.SizeTag(8)+protowire.SizeBytes(size) > int(e.request.Limits.MaxFrameBytes) {
			return nil, limited("source changes exceed frame limit")
		}
	}
	p, err := resourcev2.ToProtoSourceFrame(f)
	if err != nil {
		if f.Changes != nil && resourcev2.ErrorCode(err) == "RESOURCE_LIMIT" {
			return nil, limited("source changes exceed frame limit")
		}
		return nil, resourcev2.NewError("PROVIDER_ERROR", "invalid source frame")
	}
	if f.Changes != nil {
		nodes, fields := protoWireCost(p.ProtoReflect())
		if nodes > MaxNodes || fields > MaxFields {
			return nil, limited("source changes exceed frame limit")
		}
	}
	return p, nil
}

// logDerivedDrop logs derived facts dropped so an observation still flows: a
// warning for the session's first drop, debug after.
func (e *sourceEmitter) logDerivedDrop(ctx context.Context, err error) {
	fields := []any{"source_id", e.request.SessionID, "resource_type", e.descriptor.Type, "error_code", resourcev2.ErrorCode(err), "reason", err.Error()}
	if e.derivedDropped {
		logging.Default().Debugw(ctx, "provider derived facts dropped", fields...)
		return
	}
	e.derivedDropped = true
	logging.Default().Warnw(ctx, "provider derived facts dropped", fields...)
}

func (e *sourceEmitter) sendEncoded(f resourcev2.SourceFrame, p *resourcepb.SourceFrame) error {
	if e.owner != nil && (f.Snapshot != nil || f.SnapshotEnd != nil || f.Changes != nil) && !time.Now().Before(e.nextCatalogCheck) {
		e.nextCatalogCheck = time.Now().Add(time.Second)
		if err := sourceCatalogCheck(e.ctx, e.owner.impl, e.request, e.descriptor); err != nil {
			return err
		}
	}
	if err := e.tracker.AdmitSized(f, proto.Size(p)); err != nil {
		return err
	}
	e.sequence++
	d := sourceDelivery{frame: p, ack: make(chan error, 1), terminal: f.Reset != nil || f.Failed != nil || f.SnapshotEnd != nil && e.request.Mode == resourcev2.SourceModeSnapshot}
	select {
	case e.queue <- d:
	case <-e.ctx.Done():
		return e.contextError()
	}
	select {
	case err := <-d.ack:
		return err
	case <-e.ctx.Done():
		select {
		case err := <-d.ack:
			return err
		default:
			return e.contextError()
		}
	}
}
func (e *sourceEmitter) contextError() error {
	select {
	case <-e.stalled:
		return limited("source host stalled")
	default:
		return e.ctx.Err()
	}
}

// begin sends the first frame, which confirms a point read: admission and the
// filter of this emitter hold it whatever implements the source.
func (e *sourceEmitter) begin(ctx context.Context) error {
	if e.sequence != 0 {
		return nil
	}
	begin := &resourcev2.SourceBegin{Mode: e.request.Mode, Point: e.request.Point != nil}
	return e.send(ctx, resourcev2.SourceFrame{Begin: begin})
}

func (e *sourceEmitter) emit(ctx context.Context, f resourcev2.SourceFrame) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.begin(ctx); err != nil {
		return err
	}
	return e.send(ctx, f)
}
func (e *sourceEmitter) Snapshot(ctx context.Context, observations []resourcev2.SourceObservation) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ctx.Err(); err != nil {
		return e.contextError()
	}
	if e.ended || e.terminal {
		return resourcev2.NewError("PROVIDER_ERROR", "snapshot is already complete")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.begin(ctx); err != nil {
		return err
	}
	if e.request.Point != nil {
		// No other record of a point read crosses the wire, whoever implements the
		// source, and a batch of others alone sends nothing: the begin above has
		// opened the session, and no frame counts the batches.
		if observations = resourcev2.PointObservations(*e.request.Point, observations); len(observations) == 0 {
			return nil
		}
	}
	owned := false
	if !announcesDerivedFacts(e.ctx) {
		observations = observationsWithoutDerived(observations)
	} else {
		observations, owned = e.admitDerived(ctx, observations)
	}
	for len(observations) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.ctx.Err(); err != nil {
			return e.contextError()
		}
		f := resourcev2.SourceFrame{SessionID: e.request.SessionID, Generation: e.request.Generation, Sequence: e.sequence + 1}
		p := &resourcepb.SourceFrame{
			Version: contract.ResourceWire, SessionId: f.SessionID, Generation: f.Generation, Sequence: f.Sequence,
		}
		headerSize := proto.Size(p)
		nodes, fields := protoWireCost(p.ProtoReflect())
		nodes++  // snapshot payload
		fields++ // snapshot payload field
		snapshot := &resourcepb.SourceSnapshot{}
		payloadSize := 0
		for len(snapshot.Observations) < len(observations) && len(snapshot.Observations) < int(e.request.Limits.MaxBatchItems) {
			i := len(snapshot.Observations)
			itemSize, err := resourcev2.SourceObservationWireSize(observations[i])
			if err != nil && observations[i].Derived != nil {
				base := observations[i]
				base.Derived = nil
				if _, baseErr := resourcev2.SourceObservationWireSize(base); baseErr == nil {
					// Derived facts never fail a source: send the observation without them.
					e.logDerivedDrop(ctx, err)
					observations, owned = withoutDerivedAt(observations, i, owned)
					continue
				}
			}
			if err != nil {
				if resourcev2.ErrorCode(err) == "RESOURCE_LIMIT" {
					return limited("source observation exceeds frame limit")
				}
				return resourcev2.NewError("PROVIDER_ERROR", "invalid source observation")
			}
			nextSize := payloadSize + protowire.SizeTag(1) + protowire.SizeBytes(itemSize)
			if headerSize+protowire.SizeTag(6)+protowire.SizeBytes(nextSize) > int(e.request.Limits.MaxFrameBytes) {
				break
			}
			observation, err := resourcev2.ToProtoSourceObservation(observations[len(snapshot.Observations)])
			if err != nil {
				if resourcev2.ErrorCode(err) == "RESOURCE_LIMIT" {
					return limited("source observation exceeds frame limit")
				}
				return resourcev2.NewError("PROVIDER_ERROR", "invalid source observation")
			}
			itemNodes, itemFields := protoWireCost(observation.ProtoReflect())
			if nodes+itemNodes > MaxNodes || fields+1+itemFields > MaxFields {
				break
			}
			nodes += itemNodes
			fields += 1 + itemFields
			snapshot.Observations = append(snapshot.Observations, observation)
			payloadSize = nextSize
		}
		n := len(snapshot.Observations)
		if n == 0 {
			if observations[0].Derived == nil {
				return limited("source observation exceeds frame limit")
			}
			// Derived facts never fail a source: send the observation without them.
			e.logDerivedDrop(ctx, limited("source observation exceeds frame limit"))
			observations, owned = withoutDerivedAt(observations, 0, owned)
			continue
		}
		f.Snapshot = &resourcev2.SourceSnapshot{Observations: observations[:n]}
		p.Payload = &resourcepb.SourceFrame_Snapshot{Snapshot: snapshot}
		if err := e.sendEncoded(f, p); err != nil {
			return err
		}
		observations = observations[n:]
	}
	return nil
}
func (e *sourceEmitter) EndSnapshot(ctx context.Context, coverage resourcev2.SourceCoverage, continuity string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.begin(ctx); err != nil {
		return err
	}
	coverage = e.pointCoverage(coverage)
	err := e.send(ctx, resourcev2.SourceFrame{SnapshotEnd: &resourcev2.SourceSnapshotEnd{Coverage: coverage, Continuity: continuity}})
	if err == nil {
		e.ended = true
		e.terminal = e.request.Mode == resourcev2.SourceModeSnapshot
	}
	return err
}
func (e *sourceEmitter) Changes(ctx context.Context, changes []resourcev2.SourceChange, coverage *resourcev2.SourceCoverage) error {
	if err := e.ctx.Err(); err != nil {
		return e.contextError()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(changes) > int(e.request.Limits.MaxBatchItems) {
		return limited("source changes exceed batch limit")
	}
	if e.request.Point != nil {
		if changes = resourcev2.PointChanges(*e.request.Point, changes); len(changes) == 0 && coverage == nil {
			return nil
		}
		if coverage != nil {
			pointed := e.pointCoverage(*coverage)
			coverage = &pointed
		}
	}
	return e.emit(ctx, resourcev2.SourceFrame{Changes: &resourcev2.SourceChanges{Changes: changes, Coverage: coverage}})
}

// pointCoverage keeps a point read's enumeration and consistency and replaces
// any limitations, which a provider writes and which can name another record,
// with one fixed text. The provider's coverage is never modified.
func (e *sourceEmitter) pointCoverage(coverage resourcev2.SourceCoverage) resourcev2.SourceCoverage {
	if e.request.Point != nil && len(coverage.Limitations) != 0 {
		coverage.Limitations = []string{"point read limited"}
	}
	return coverage
}
func (e *sourceEmitter) Reset(ctx context.Context, reason, message string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.begin(ctx); err != nil {
		return err
	}
	if e.request.Point != nil {
		// A provider's words can name another record: a point read keeps the reason.
		message = "point read reset"
	}
	err := e.send(ctx, resourcev2.SourceFrame{Reset: &resourcev2.SourceReset{Reason: reason, Message: message}})
	if err == nil {
		e.terminal = true
	}
	return err
}
func (e *sourceEmitter) failure(ctx context.Context, err error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.terminal {
		return nil
	}
	code := resourcev2.ErrorCode(err)
	if code == "RESET_REQUIRED" {
		err := e.send(ctx, resourcev2.SourceFrame{Reset: &resourcev2.SourceReset{Reason: resourcev2.SourceResetBindingChanged, Message: "source binding changed"}})
		if err == nil {
			e.terminal = true
		}
		return err
	}
	message := "source operation failed"
	var typed *resourcev2.ResourceOperationError
	if errors.As(err, &typed) && code == "INTERNAL" && typed.Message == "source ended before snapshot boundary" {
		message = typed.Message
	}
	sendErr := e.send(ctx, resourcev2.SourceFrame{Failed: &resourcev2.SourceFailure{Code: code, Message: message}})
	if sendErr == nil {
		e.terminal = true
	}
	return sendErr
}
