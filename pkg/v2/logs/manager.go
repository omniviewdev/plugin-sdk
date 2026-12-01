package logsv2

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/omniviewdev/plugin-sdk/internal/producers"
	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	"github.com/omniviewdev/plugin-sdk/settings"
)

const (
	// sessionCloseTimeout bounds how long CloseSession waits for a session's goroutines.
	sessionCloseTimeout = 10 * time.Second
	// streamOutputBuffer is the room of the output the sessions share. It is small on purpose:
	// a batch is up to 1 MiB, and what the output holds is not held by the flow budget.
	streamOutputBuffer = 4
)

// Why a session's context ended. A cause that is none of these is the end of the connection
// the session ran on.
var (
	errSessionClosed = errors.New("log session closed")
	errPluginStopped = errors.New("log plugin stopped")
	errStreamClosed  = errors.New("log stream closed")
	// errSessionCompleted is the cause the scheduler gives its own end when it ran out of work.
	errSessionCompleted = errors.New("log session completed")
)

// ManagerConfig configures the Manager.
type ManagerConfig struct {
	Logger    logging.Logger
	Settings  settings.Provider
	Resources map[string]LogResource
	Kinds     map[string]SourceKind
	// Clock is optional: nil is the real clock.
	Clock timeutil.Clock
	// Jitter is optional: it spreads a reconnect delay; nil is a random spread of 20% around it.
	Jitter func(time.Duration) time.Duration
}

// Manager runs the log sessions of a plugin process.
type Manager struct {
	log                logging.Logger
	settings           settings.Provider
	resources          map[string]LogResource
	kinds              map[string]SourceKind
	clock              timeutil.Clock
	jitter             func(time.Duration) time.Duration
	connectionProvider resourcev2.ConnectionContextProvider

	mu       sync.RWMutex
	sessions map[string]*session
	closed   bool // set by Close and Wait: no session is admitted from then on
	out      chan StreamOutput
	stream   *outputStream // the stream that carries the output, nil when none is open

	// late holds the ended frames of the sessions whose consumer did not take them within the
	// grace of the end. The stream sends them as the consumer comes back; lateWake tells it there
	// is one.
	lateMu   sync.Mutex
	late     []StreamOutput
	lateWake chan struct{}

	// running counts the sessions that were admitted and have not finished, started under mu
	// with the check of closed, so that Close and Wait cannot miss a session or race one.
	running producers.Group
}

var _ Provider = (*Manager)(nil)

// session is a session as the manager holds it: its scheduler and, once the scheduler has
// ended, the last picture of it.
type session struct {
	id    string
	sched *scheduler
}

// outputStream is the stream that carries the output of every session; a manager has at most one.
type outputStream struct {
	ctx context.Context
	// ended is set, under the manager's lock, by whoever ends the stream first; done is closed then.
	ended bool
	done  chan struct{}
}

// NewManager checks the registration and the configuration and returns a manager. A registration
// that is beyond the bounds of PluginOpts is refused with the class INVALID_REQUEST.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if err := validateRegistration(cfg.Resources, cfg.Kinds); err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = logging.NewNop()
	}
	clock := cfg.Clock
	if clock == nil {
		clock = timeutil.RealClock{}
	}
	jitter := cfg.Jitter
	if jitter == nil {
		jitter = defaultJitter
	}
	return &Manager{
		log:       logger.Named("logs.v2.manager"),
		settings:  cfg.Settings,
		resources: maps.Clone(cfg.Resources),
		kinds:     maps.Clone(cfg.Kinds),
		clock:     clock,
		jitter:    jitter,
		sessions:  make(map[string]*session),
		out:       make(chan StreamOutput, streamOutputBuffer),
		lateWake:  make(chan struct{}, 1),
	}, nil
}

// defaultJitter spreads a delay by up to 20% either way.
func defaultJitter(d time.Duration) time.Duration {
	spread := int64(d / 5)
	if spread <= 0 {
		return d
	}
	return d - time.Duration(spread) + time.Duration(rand.Int64N(2*spread+1))
}

// validateRegistration refuses a registration that cannot work: a resource without a resolver, a
// kind that cannot open, a key that is empty, repeated or not UTF-8 text within its bound.
func validateRegistration(resources map[string]LogResource, kinds map[string]SourceKind) error {
	for key, r := range resources {
		if err := validateResource(key, &r); err != nil {
			return err
		}
	}
	for key, k := range kinds {
		if key == "" || k.Open == nil {
			return resourceError("INVALID_REQUEST", fmt.Sprintf("Source kind %s requires a key and an Open function.", clip(key)))
		}
		if err := registrationText("The key of a source kind", key, MaxKindKeyBytes); err != nil {
			return err
		}
	}
	return nil
}

// validateResource refuses a log resource whose resolver, ceiling, dimensions or options cannot work.
func validateResource(key string, r *LogResource) error {
	if key == "" {
		return resourceError("INVALID_REQUEST", "A log resource requires a key.")
	}
	if err := registrationText("The key of a log resource", key, MaxResourceKeyBytes); err != nil {
		return err
	}
	if r.Resolve == nil {
		return resourceError("INVALID_REQUEST", fmt.Sprintf("Log resource %q requires a resolver.", key))
	}
	if r.LimitCeiling < 0 || r.LimitCeiling > MaxLimitCeiling {
		return resourceError("INVALID_REQUEST", fmt.Sprintf("Log resource %q has a limit ceiling that is not between 0 and %d.", key, MaxLimitCeiling))
	}
	seen := make(map[string]struct{}, len(r.Dimensions))
	for _, d := range r.Dimensions {
		if _, dup := seen[d.Key]; d.Key == "" || dup {
			return resourceError("INVALID_REQUEST", fmt.Sprintf("Log resource %q has an empty or repeated dimension.", key))
		}
		seen[d.Key] = struct{}{}
		if err := registrationText(fmt.Sprintf("The key of a dimension of log resource %q", key), d.Key, MaxDimensionKeyBytes); err != nil {
			return err
		}
		if err := registrationText(fmt.Sprintf("The label of a dimension of log resource %q", key), d.Label, MaxDisplayLabelBytes); err != nil {
			return err
		}
	}
	kindsSeen := make(map[OptionKind]struct{}, len(r.Options))
	for _, o := range r.Options {
		if _, dup := kindsSeen[o.Kind]; dup || o.Kind < OptionSince || o.Kind > OptionTail {
			return resourceError("INVALID_REQUEST", fmt.Sprintf("Log resource %q has an unknown or repeated option.", key))
		}
		kindsSeen[o.Kind] = struct{}{}
		if err := registrationText(fmt.Sprintf("The label of an option of log resource %q", key), o.Label, MaxDisplayLabelBytes); err != nil {
			return err
		}
	}
	return nil
}

// effectiveCeiling is the highest limit a resource accepts.
func effectiveCeiling(r LogResource) int32 {
	if r.LimitCeiling > 0 {
		return r.LimitCeiling
	}
	return SDKLimitCeiling
}

// BindConnectionContextProvider binds sessions to the active source generation.
func (m *Manager) BindConnectionContextProvider(provider resourcev2.ConnectionContextProvider) {
	m.connectionProvider = provider
}

// GetSupportedResources lists every resource kind with its dimensions, ceiling and options.
func (m *Manager) GetSupportedResources(*types.PluginContext) ([]ResourceInfo, error) {
	out := make([]ResourceInfo, 0, len(m.resources))
	for _, key := range slices.Sorted(maps.Keys(m.resources)) {
		r := m.resources[key]
		out = append(out, ResourceInfo{
			Resource:     key,
			Dimensions:   slices.Clone(r.Dimensions),
			LimitCeiling: effectiveCeiling(r),
			Options:      slices.Clone(r.Options),
		})
	}
	return out, nil
}

// CreateSession opens a session on one origin. It returns once the origin's catalog has been
// listed, with a snapshot of it. The session outlives the call: its lifetime is the lease on
// the connection it runs on, and it ends with CloseSession, the retirement of the connection
// or the manager.
//
// The lease on the configured connection is held until the session's scheduler and every
// stream it opened have returned. Retirement cancels the session, but cannot destroy a client
// that is still in use.
func (m *Manager) CreateSession(pluginctx *types.PluginContext, opts CreateSessionOptions) (*Session, error) {
	if pluginctx == nil {
		return nil, resourceError("INVALID_REQUEST", "Plugin context is required.")
	}
	if len(opts.Origins) != 1 {
		return nil, resourceError("INVALID_REQUEST", "A log session takes exactly one origin.")
	}
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	origin := opts.Origins[0]
	if err := validateRoute(pluginctx, origin); err != nil {
		return nil, err
	}
	if _, ok := m.resources[origin.ResourceKey]; !ok {
		return nil, resourceError("UNSUPPORTED", "Logs are not supported for this resource kind.")
	}

	type result struct {
		session *Session
		err     error
	}
	accepted := make(chan result, 1)
	copyContext := *pluginctx
	if copyContext.Context == nil {
		copyContext.Context = context.Background()
	}
	// Creation cancellation reaches the listing of the catalog; it is cut at acceptance, when
	// the lease, not the call, takes over the lifetime.
	creation := copyContext.Context
	acquisition, cancelAcquisition := context.WithCancel(context.WithoutCancel(creation))
	stopCreation := context.AfterFunc(creation, cancelAcquisition)
	copyContext.Context = acquisition
	go func() {
		defer cancelAcquisition()
		defer stopCreation()
		published := false
		err := resourcev2.WithUtilityConnection(
			&copyContext, m.connectionProvider, origin.Reference, origin.Route,
			func(bound *types.PluginContext) error {
				sess, snapshot, err := m.startSession(bound, opts)
				if err != nil {
					return err
				}
				if !stopCreation() || creation.Err() != nil {
					cancelAcquisition()
					m.discard(sess)
					return creation.Err()
				}
				accepted <- result{session: snapshot}
				published = true
				<-sess.sched.done
				return nil
			},
		)
		if !published {
			accepted <- result{err: err}
		}
	}()
	res := <-accepted
	return res.session, res.err
}

// startSession lists the origin's catalog, registers the session and starts its scheduler.
func (m *Manager) startSession(pluginctx *types.PluginContext, opts CreateSessionOptions) (*session, *Session, error) {
	origin := opts.Origins[0]
	resource := m.resources[origin.ResourceKey]
	sessionID := opts.SessionID
	if sessionID == "" {
		sessionID = uuid.NewString()
	}
	m.mu.RLock()
	_, exists := m.sessions[sessionID]
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return nil, nil, closedError()
	}
	if exists {
		return nil, nil, resourceError("CONFLICT", "Log session ID already exists.")
	}
	sel, err := compileSelection(opts.Selection)
	if err != nil {
		return nil, nil, err
	}
	ceiling := effectiveCeiling(resource)
	limit := opts.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	limit = min(limit, ceiling)

	parent := pluginctx.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancelCause(parent)
	pctx := *pluginctx
	pctx.Context = ctx
	if m.settings != nil {
		pctx.SetSettingsProvider(m.settings)
	}
	logger := m.log.With(logging.String("session_id", sessionID), logging.String("resource_key", origin.ResourceKey))
	pctx.Logger = logger

	listed, err := m.resolve(resource, &pctx, logger, ResolveRequest{Origin: origin, Watch: opts.Options.Follow})
	if err != nil {
		cancel(err)
		return nil, nil, err
	}
	if listed == nil {
		listed = &ResolveResult{}
	}
	sched := newScheduler(schedulerConfig{
		manager: m, id: sessionID, ctx: ctx, cancel: cancel, pctx: &pctx, origin: origin,
		dims: resource.Dimensions, ceiling: int(ceiling), limit: int(limit), options: opts.Options,
		selection: sel, listed: listed, logger: logger,
	})
	sess := &session{id: sessionID, sched: sched}

	m.mu.Lock()
	switch {
	case m.closed:
		m.mu.Unlock()
		cancel(errPluginStopped)
		return nil, nil, closedError()
	case m.sessions[sessionID] != nil:
		m.mu.Unlock()
		cancel(errSessionClosed)
		return nil, nil, resourceError("CONFLICT", "Log session ID already exists.")
	}
	if !m.running.Start(1) {
		// Not reachable: the group ends only after Close or Wait has set closed, checked above.
		m.mu.Unlock()
		cancel(errPluginStopped)
		return nil, nil, closedError()
	}
	m.sessions[sessionID] = sess
	m.mu.Unlock()

	go func() {
		defer m.running.Done()
		sched.run()
	}()
	snapshot, err := sess.snapshot(true)
	if err != nil {
		return nil, nil, err
	}
	return sess, snapshot, nil
}

// discard ends a session that was started and never accepted.
func (m *Manager) discard(sess *session) {
	sess.sched.cancel(errSessionClosed)
	m.mu.Lock()
	if m.sessions[sess.id] == sess {
		delete(m.sessions, sess.id)
	}
	m.mu.Unlock()
	<-sess.sched.done
}

func (m *Manager) session(id string) (*session, error) {
	m.mu.RLock()
	sess, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return nil, resourceError("NOT_FOUND", "Log session was not found.")
	}
	return sess, nil
}

// snapshot returns the session as it is now, or as it ended. The sources of the catalog are part of
// it only when withSources is set: a list of the sessions must not grow with the catalog of each.
func (s *session) snapshot(withSources bool) (*Session, error) {
	var out *Session
	if err := s.sched.call(func() { out = s.sched.snapshot(withSources) }); err != nil {
		if final := s.sched.final.Load(); final != nil {
			if withSources {
				return final.session, nil
			}
			listed := *final.session
			listed.Sources = nil
			return &listed, nil
		}
		return nil, err
	}
	return out, nil
}

// view returns the catalog of the session as it is now, or as it ended.
func (s *session) view() (*catalogView, error) {
	var out *catalogView
	if err := s.sched.call(func() { out = s.sched.currentView() }); err != nil {
		if final := s.sched.final.Load(); final != nil {
			return final.view, nil
		}
		return nil, err
	}
	return out, nil
}

// UpdateSelection replaces the selection of a session, and its limit unless limit is zero. It
// returns the applied revision and never waits on output. The zero selection selects nothing: it
// deselects every source and stops every stream.
func (m *Manager) UpdateSelection(
	_ *types.PluginContext, sessionID string, selection SourceSelection, limit int32,
) (SelectionResult, error) {
	sess, err := m.session(sessionID)
	if err != nil {
		return SelectionResult{}, err
	}
	if limit < 0 {
		return SelectionResult{}, resourceError("INVALID_REQUEST", "The limit must not be negative.")
	}
	if err = resourcev2.ValidateMetadata(selection); err != nil {
		return SelectionResult{}, err
	}
	sel, err := compileSelection(selection)
	if err != nil {
		return SelectionResult{}, err
	}
	var result SelectionResult
	if err = sess.sched.call(func() { result = sess.sched.updateSelection(sel, int(limit)) }); err != nil {
		return SelectionResult{}, sessionEndedError()
	}
	return result, nil
}

// sessionEndedError is what an update gets from a session that has ended.
func sessionEndedError() error {
	return resourceError("CONFLICT", "Log session has ended; its selection can no longer change.")
}

// ListSources pages the catalog of a session.
func (m *Manager) ListSources(_ *types.PluginContext, sessionID string, req ListSourcesRequest) (*SourcePage, error) {
	sess, err := m.session(sessionID)
	if err != nil {
		return nil, err
	}
	view, err := sess.view()
	if err != nil {
		return nil, err
	}
	return view.list(req)
}

// ListFacetValues pages the values of one dimension of a session's catalog.
func (m *Manager) ListFacetValues(_ *types.PluginContext, sessionID string, req FacetValuesRequest) (*FacetValuePage, error) {
	sess, err := m.session(sessionID)
	if err != nil {
		return nil, err
	}
	view, err := sess.view()
	if err != nil {
		return nil, err
	}
	return view.facetValues(req)
}

// GetSession returns a snapshot of a session, with the sources of its catalog that a snapshot lists.
func (m *Manager) GetSession(_ *types.PluginContext, sessionID string) (*Session, error) {
	sess, err := m.session(sessionID)
	if err != nil {
		return nil, err
	}
	return sess.snapshot(true)
}

// ListSessions returns snapshots of every session, by ID, without their sources: the list is not
// paged, so it would grow with the catalog of every session. GetSession and ListSources give the
// sources of one.
func (m *Manager) ListSessions(_ *types.PluginContext) ([]*Session, error) {
	m.mu.RLock()
	sessions := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.RUnlock()
	slices.SortFunc(sessions, func(a, b *session) int { return cmp.Compare(a.id, b.id) })
	out := make([]*Session, 0, len(sessions))
	for _, s := range sessions {
		snapshot, err := s.snapshot(false)
		if err != nil {
			continue
		}
		out = append(out, snapshot)
	}
	return out, nil
}

// CloseSession ends a session, and waits up to the shutdown timeout for what it holds to be
// released. It forgets the session even when the wait runs out.
func (m *Manager) CloseSession(_ *types.PluginContext, sessionID string) error {
	sess, err := m.endSession(sessionID)
	if err != nil {
		return err
	}
	select {
	case <-sess.sched.done:
	case <-m.clock.After(sessionCloseTimeout):
		m.log.Warnw(context.Background(), "CloseSession timed out waiting for the session", "session_id", sessionID)
	}
	return nil
}

// endSession forgets a session and tells its scheduler to end. It does not wait for it.
func (m *Manager) endSession(sessionID string) (*session, error) {
	m.mu.Lock()
	sess, ok := m.sessions[sessionID]
	if !ok {
		m.mu.Unlock()
		return nil, resourceError("NOT_FOUND", "Log session was not found.")
	}
	delete(m.sessions, sessionID)
	m.mu.Unlock()
	sess.sched.cancel(errSessionClosed)
	return sess, nil
}

// Stream returns the output every session shares. One stream carries all of it: a second one while
// one is open is refused with CONFLICT, because two readers of one output would split its frames
// between them, and the end of either would close the sessions of both. A context that ends, or
// an input that closes, ends the stream and closes every session; a StreamInput with the close
// command closes one, without waiting for it.
func (m *Manager) Stream(ctx context.Context, in <-chan StreamInput) (<-chan StreamOutput, error) {
	m.mu.Lock()
	if open := m.stream; open != nil {
		if open.ctx.Err() == nil {
			m.mu.Unlock()
			return nil, resourceError("CONFLICT", "A log stream is already open: the sessions of a plugin share one.")
		}
		m.endStreamLocked(open) // its context ended, and its input loop has not noticed yet
	}
	st := &outputStream{ctx: ctx, done: make(chan struct{})}
	m.stream = st
	m.mu.Unlock()
	go m.handleInput(st, in)
	go m.forwardLate(st)
	return m.out, nil
}

func (m *Manager) handleInput(st *outputStream, in <-chan StreamInput) {
	defer func() {
		m.mu.Lock()
		m.endStreamLocked(st)
		m.mu.Unlock()
	}()
	for {
		select {
		case <-st.ctx.Done():
			return
		case input, ok := <-in:
			if !ok {
				return
			}
			if input.Command == StreamCommandClose {
				if _, err := m.endSession(input.SessionID); err != nil {
					m.log.Debugw(st.ctx, "stream close command failed", "session_id", input.SessionID)
				}
			}
		}
	}
}

// endStreamLocked ends a stream and closes every session. Whoever ends a stream first does it: a
// stream that was ended already leaves the sessions of the one after it alone.
func (m *Manager) endStreamLocked(st *outputStream) {
	if st.ended {
		return
	}
	st.ended = true
	close(st.done)
	if m.stream == st {
		m.stream = nil
	}
	for id, s := range m.sessions {
		s.sched.cancel(errStreamClosed)
		delete(m.sessions, id)
	}
	// Nobody reads what a session could not deliver any more.
	m.lateMu.Lock()
	m.late = nil
	m.lateMu.Unlock()
}

// deliverLate takes the end of a session that its consumer was too slow to take. The scheduler
// of a session that ends gives the consumer a grace to take what is queued, and cannot wait
// beyond it: the connection the session ran on is released when it returns. The frame that says
// how the session ended must reach the consumer all the same, so the stream sends it, in the order
// the sessions ended, when the consumer reads. There is at most one for each session.
func (m *Manager) deliverLate(f StreamOutput) {
	m.lateMu.Lock()
	m.late = append(m.late, f)
	m.lateMu.Unlock()
	select {
	case m.lateWake <- struct{}{}:
	default:
	}
}

// forwardLate sends the late ended frames to the output for as long as the stream lasts.
func (m *Manager) forwardLate(st *outputStream) {
	for {
		f, ok := m.nextLate()
		if !ok {
			select {
			case <-m.lateWake:
				continue
			case <-st.done:
				return
			}
		}
		select {
		case m.out <- f:
		case <-st.done:
			return
		}
	}
}

func (m *Manager) nextLate() (StreamOutput, bool) {
	m.lateMu.Lock()
	defer m.lateMu.Unlock()
	if len(m.late) == 0 {
		return StreamOutput{}, false
	}
	f := m.late[0]
	m.late[0] = StreamOutput{}
	m.late = m.late[1:]
	return f, true
}

// Wait stops the manager from taking sessions and blocks until the sessions it holds have
// finished. Unlike Close it cancels none of them. A start that comes after Wait began is
// refused with a CONNECTION_ERROR.
func (m *Manager) Wait() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.running.Wait()
}

// Close refuses every later session, ends the active ones and waits for them. It may be
// called more than once, and concurrently, as may Wait.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	for id, s := range m.sessions {
		s.sched.cancel(errPluginStopped)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	m.running.Wait()
}

// closedError is what a start gets from a manager that has been closed, or has begun to wait.
func closedError() error {
	return resourceError("CONNECTION_ERROR", "Log manager is closed.")
}

// resolve calls the plugin's resolver. A panic in it is an INTERNAL error of the creation, with
// the panic and its stack in the log: it never ends the plugin.
func (m *Manager) resolve(
	resource LogResource, pctx *types.PluginContext, logger logging.Logger, req ResolveRequest,
) (result *ResolveResult, err error) {
	defer func() {
		if p := recover(); p != nil {
			logger.Errorw(pctx.Context, "a log resolver panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			result, err = nil, resourceError("INTERNAL", "The log resolver failed unexpectedly.")
		}
	}()
	return resource.Resolve(pctx, req)
}
