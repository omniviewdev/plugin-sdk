package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Effect names a subsystem a setting drives. A setting that declares an effect says that changing
// its value makes that subsystem react, so the host or the SDK runs the reaction and the plugin does
// not have to watch the setting itself. An effect the receiver does not know is ignored, so a plugin
// may declare an effect that only newer hosts act on.
type Effect string

const (
	// EffectConnectionDiscovery re-runs connection discovery of the plugin when the setting changes:
	// the host asks the plugin to load its connections again, and publishes the result to every window.
	// Connections that are no longer discovered are retired, and the ones that are new appear. Nothing
	// restarts and no other connection is touched.
	EffectConnectionDiscovery Effect = "connections.discovery"
)

// Change is the move of one setting inside a committed batch.
type Change struct {
	// Old is the value before the batch. After coalescing, it is the value before the first batch folded in.
	Old any
	// New is the value after the batch. After coalescing, it is the value after the last batch folded in.
	New any
}

// ChangeSet is the settings that moved in one delivery, by setting ID. IDs are in the form the provider
// takes: opaque inside a plugin, category.setting for the host's own settings. Values are the settings' real
// values, secrets included, so a ChangeSet must never be logged or sent anywhere. It is not safe to
// modify the values it holds.
type ChangeSet struct {
	changes map[string]Change
}

// NewChangeSet returns a set that holds a copy of changes. Keys whose value did not move are dropped.
func NewChangeSet(changes map[string]Change) ChangeSet {
	set := ChangeSet{changes: make(map[string]Change, len(changes))}
	for id, change := range changes {
		if !ValuesEqual(change.Old, change.New) {
			set.changes[id] = change
		}
	}
	return set
}

// DiffValues returns the set of the keys of next whose value is not the one in prev. A key that is missing
// from prev counts as moved from nil.
func DiffValues(prev, next map[string]any) ChangeSet {
	changes := make(map[string]Change, len(next))
	for id, value := range next {
		changes[id] = Change{Old: prev[id], New: value}
	}
	return NewChangeSet(changes)
}

// Len returns how many settings moved.
func (s ChangeSet) Len() int { return len(s.changes) }

// Keys returns the IDs of the settings that moved, sorted.
func (s ChangeSet) Keys() []string { return slices.Sorted(maps.Keys(s.changes)) }

// Get returns the change of one setting.
func (s ChangeSet) Get(id string) (Change, bool) {
	change, ok := s.changes[id]
	return change, ok
}

// Has reports whether any of the settings moved.
func (s ChangeSet) Has(ids ...string) bool {
	for _, id := range ids {
		if _, ok := s.changes[id]; ok {
			return true
		}
	}
	return false
}

// Select returns the part of the set whose IDs the matcher accepts.
func (s ChangeSet) Select(match Matcher) ChangeSet {
	out := ChangeSet{changes: make(map[string]Change)}
	for id, change := range s.changes {
		if match(id) {
			out.changes[id] = change
		}
	}
	return out
}

// Matcher chooses the setting IDs a subscription is told about.
type Matcher func(id string) bool

// Keys matches exactly the given setting IDs.
func Keys(ids ...string) Matcher {
	return func(id string) bool { return slices.Contains(ids, id) }
}

// AnyKey matches every setting.
func AnyKey() Matcher { return func(string) bool { return true } }

// ChangeHandler reacts to the settings it subscribed to. It is called by one goroutine at a time and in
// order, with the changes that arrived since its last call folded into one set. The context ends when the
// subscription is cancelled or the notifier closes, and a handler that does slow work must stop on it.
type ChangeHandler func(ctx context.Context, set ChangeSet)

// ValuesEqual reports whether two setting values are the same value. A value that came through JSON
// ([]any) equals the typed one that produced it ([]string).
func ValuesEqual(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && string(left) == string(right)
}

// Typed is one setting's change decoded to a type.
type Typed[T any] struct {
	Old, New T
}

// Watch calls fn when the setting moves, with its old and new value decoded to T. A value that does not
// decode to T is skipped and logged without its content. The returned function cancels the subscription.
func Watch[T any](p Provider, id string, fn func(ctx context.Context, change Typed[T])) (cancel func()) {
	return p.Subscribe(Keys(id), func(ctx context.Context, set ChangeSet) {
		change, ok := set.Get(id)
		if !ok {
			return
		}
		var typed Typed[T]
		var err error
		if typed.Old, err = decodeTo[T](change.Old); err == nil {
			typed.New, err = decodeTo[T](change.New)
		}
		if err != nil {
			zap.S().Warnw("setting change does not decode to the watched type", "setting", id, "type", fmt.Sprintf("%T", typed.New))
			return
		}
		fn(ctx, typed)
	})
}

func decodeTo[T any](value any) (T, error) {
	var out T
	if typed, ok := value.(T); ok {
		return typed, nil
	}
	if value == nil {
		return out, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(encoded, &out)
	return out, err
}

type baselineKey struct{}

// WithBaseline marks a commit as the delivery of values that already are the settings in effect, such
// as the host handing a plugin its stored values when it starts. A baseline commit sets the values and
// tells no subscriber, since nothing moved.
func WithBaseline(ctx context.Context) context.Context {
	return context.WithValue(ctx, baselineKey{}, true)
}

// IsBaseline reports whether the context marks a baseline commit.
func IsBaseline(ctx context.Context) bool {
	baseline, _ := ctx.Value(baselineKey{}).(bool)
	return baseline
}

// NotifierOptions tune a Notifier. Zero values give the defaults.
type NotifierOptions struct {
	// Debounce is how long a subscription waits for more changes before it delivers. Default 100ms.
	Debounce time.Duration
	// MaxDelay bounds how long steady changes can postpone a delivery. Default ten times Debounce.
	MaxDelay time.Duration
	// Logger reports a panic of a handler. Nil disables logging.
	Logger *zap.SugaredLogger
}

const defaultDebounce = 100 * time.Millisecond

// Notifier delivers setting changes to the subscriptions that asked for them. A subscription sees only
// the settings its matcher accepts, gets one delivery at a time in the order the changes happened, and
// gets changes that arrive close together as one delivery. No change is lost: one that arrives while a
// handler runs is delivered after it returns. After Close no handler runs or starts.
type Notifier struct {
	debounce time.Duration
	maxDelay time.Duration
	logger   *zap.SugaredLogger

	mu     sync.Mutex
	subs   map[*subscription]struct{}
	closed bool
	wg     sync.WaitGroup
}

// NewNotifier returns a Notifier that delivers after the debounce window.
func NewNotifier(opts NotifierOptions) *Notifier {
	if opts.Debounce <= 0 {
		opts.Debounce = defaultDebounce
	}
	if opts.MaxDelay <= 0 {
		opts.MaxDelay = 10 * opts.Debounce
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop().Sugar()
	}
	return &Notifier{debounce: opts.Debounce, maxDelay: opts.MaxDelay, logger: opts.Logger, subs: make(map[*subscription]struct{})}
}

// Subscribe registers fn for the settings the matcher accepts. The returned function cancels the
// subscription without waiting: a handler that is running sees its context end, and none starts after.
// On a closed Notifier the subscription never fires.
func (n *Notifier) Subscribe(match Matcher, fn ChangeHandler) (cancel func()) {
	ctx, stop := context.WithCancel(context.Background())
	sub := &subscription{n: n, match: match, fn: fn, ctx: ctx, stop: stop, pending: make(map[string]Change)}
	sub.idle = sync.NewCond(&sub.mu)
	n.mu.Lock()
	if n.closed {
		sub.closed = true
		stop()
	} else {
		n.subs[sub] = struct{}{}
	}
	n.mu.Unlock()
	return func() { n.remove(sub) }
}

// Publish hands a committed change to every subscription it concerns. It never blocks on a handler.
func (n *Notifier) Publish(set ChangeSet) {
	if set.Len() == 0 {
		return
	}
	n.mu.Lock()
	subs := make([]*subscription, 0, len(n.subs))
	for sub := range n.subs {
		subs = append(subs, sub)
	}
	n.mu.Unlock()
	for _, sub := range subs {
		sub.publish(set)
	}
}

// Flush delivers what is pending now and waits until every handler is idle, or until ctx ends.
func (n *Notifier) Flush(ctx context.Context) error {
	n.mu.Lock()
	subs := make([]*subscription, 0, len(n.subs))
	for sub := range n.subs {
		subs = append(subs, sub)
	}
	n.mu.Unlock()
	stop := context.AfterFunc(ctx, func() {
		for _, sub := range subs {
			sub.mu.Lock()
			sub.idle.Broadcast()
			sub.mu.Unlock()
		}
	})
	defer stop()
	for _, sub := range subs {
		if err := sub.flush(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Close cancels every subscription and waits for the handlers that run to return. It is safe to call
// more than once. A handler must not call Close.
func (n *Notifier) Close() {
	n.mu.Lock()
	n.closed = true
	// Close each subscription under n.mu: a timer that fired before this point has started its handler
	// (and added to wg) by the time sub.close returns, and none starts after, so wg.Wait sees them all.
	for sub := range n.subs {
		sub.close()
	}
	n.subs = make(map[*subscription]struct{})
	n.mu.Unlock()
	n.wg.Wait()
}

func (n *Notifier) remove(sub *subscription) {
	// Close under n.mu so a concurrent Close either finds the subscription or sees it already closed.
	n.mu.Lock()
	delete(n.subs, sub)
	sub.close()
	n.mu.Unlock()
}

type subscription struct {
	n     *Notifier
	match Matcher
	fn    ChangeHandler
	ctx   context.Context
	stop  context.CancelFunc

	mu      sync.Mutex
	idle    *sync.Cond
	pending map[string]Change
	first   time.Time // when the oldest pending change arrived
	timer   *time.Timer
	running bool
	closed  bool
}

func (s *subscription) publish(set ChangeSet) {
	mine := set.Select(s.match)
	if mine.Len() == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for id, change := range mine.changes {
		if held, ok := s.pending[id]; ok {
			change.Old = held.Old
		}
		if ValuesEqual(change.Old, change.New) {
			delete(s.pending, id) // the setting went back to where this subscription last saw it
			continue
		}
		s.pending[id] = change
	}
	if len(s.pending) == 0 {
		s.disarm()
		s.idle.Broadcast()
		return
	}
	if !s.running {
		s.arm()
	}
}

// arm schedules a delivery after the debounce, never later than the max delay after the oldest pending change.
func (s *subscription) arm() {
	now := time.Now()
	if s.first.IsZero() {
		s.first = now
	}
	delay := min(s.n.debounce, s.n.maxDelay-now.Sub(s.first))
	delay = max(delay, 0)
	if s.timer == nil {
		s.timer = time.AfterFunc(delay, s.fire)
		return
	}
	s.timer.Reset(delay)
}

func (s *subscription) disarm() {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.first = time.Time{}
}

// fire starts a delivery of what is pending, unless one is running (it will rearm when it returns).
func (s *subscription) fire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startLocked()
}

func (s *subscription) startLocked() {
	if s.closed || s.running || len(s.pending) == 0 {
		return
	}
	set := ChangeSet{changes: s.pending}
	s.pending = make(map[string]Change)
	s.first = time.Time{}
	s.running = true
	s.n.wg.Add(1) // closed is set under mu before Close waits, so this cannot race the wait
	go s.run(set)
}

func (s *subscription) run(set ChangeSet) {
	defer s.n.wg.Done()
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.n.logger.Warnw("settings change handler panicked", "recovered", recovered)
			}
		}()
		s.fn(s.ctx, set)
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	if !s.closed && len(s.pending) > 0 {
		s.arm()
	}
	s.idle.Broadcast()
}

func (s *subscription) flush(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.closed && (s.running || len(s.pending) > 0) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !s.running {
			s.disarm()
			s.startLocked()
		}
		s.idle.Wait()
	}
	return ctx.Err()
}

func (s *subscription) close() {
	s.mu.Lock()
	s.closed = true
	s.pending = nil
	s.disarm()
	s.idle.Broadcast()
	s.mu.Unlock()
	s.stop()
}
