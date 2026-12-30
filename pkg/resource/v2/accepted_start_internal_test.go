package resourcev2

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// answeredPlugin makes clients that are the accepted name of their start, and writes down what became of them.
type answeredPlugin struct {
	*Controller[string]
	mu     sync.Mutex
	events []string
	// create, when set, is waited for by each CreateClient. destroy is what DestroyClient answers.
	create  func(ctx context.Context, accepted string) error
	destroy error
}

func newAnsweredPlugin(t *testing.T) *answeredPlugin {
	t.Helper()
	p := &answeredPlugin{}
	controller, err := NewController(Config[string]{
		Catalog: func(context.Context, CatalogRequest) (Catalog, error) { return Catalog{}, nil },
		Lifecycle: &Lifecycle[string]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: "a"}}, nil
			},
			CreateClient: func(ctx context.Context, _ types.Connection) (*string, error) {
				accepted, _ := AcceptedTarget(ctx)
				p.note("create " + accepted)
				if p.create != nil {
					if err := p.create(ctx, accepted); err != nil {
						return nil, err
					}
				}
				return &accepted, nil
			},
			DestroyClient: func(_ context.Context, client *string) error {
				p.note("destroy " + *client)
				return p.destroy
			},
		},
	})
	require.NoError(t, err)
	p.Controller = controller
	t.Cleanup(func() { _ = controller.Close() })
	_, err = controller.LoadConnections(t.Context())
	require.NoError(t, err)
	return p
}

func (p *answeredPlugin) note(event string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
}

func (p *answeredPlugin) happened() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

// start starts "a", with the answer that accepted is, and tells the client's ID.
func (p *answeredPlugin) start(ctx context.Context, accepted string) (string, error) {
	if accepted != "" {
		ctx = WithAcceptedTarget(ctx, accepted)
	}
	status, err := p.StartConnection(ctx, "a")
	return status.ClientID, err
}

type startAnswer struct {
	id  string
	err error
}

func (p *answeredPlugin) startAside(ctx context.Context, accepted string) <-chan startAnswer {
	answer := make(chan startAnswer, 1)
	go func() {
		id, err := p.start(ctx, accepted)
		answer <- startAnswer{id, err}
	}()
	return answer
}

// use holds the client that runs, as a session or a watch does, until release. ended is closed when it is told to end.
func (p *answeredPlugin) use(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	leased, _, done, err := p.lease(t.Context(), AccessRoute{Connection: "a"})
	require.NoError(t, err)
	release := sync.OnceFunc(done)
	t.Cleanup(release)
	return leased.Done(), release
}

func (p *answeredPlugin) awaitPending(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		status, err := p.GetConnectionStatus(t.Context(), "a")
		return err == nil && status.Status == types.ConnectionStatusPending
	}, 5*time.Second, time.Millisecond)
}

// The host did not stop the connection that it holds. The client of before the answer is not joined.
func TestAStartWithAnAnswerEndsTheClientThatWasMadeWithoutIt(t *testing.T) {
	p := newAnsweredPlugin(t)
	before, err := p.start(t.Context(), "")
	require.NoError(t, err)
	ended, release := p.use(t)

	answered := p.startAside(t.Context(), "two")
	select {
	case <-ended:
	case got := <-answered:
		t.Fatalf("the start joined the client of before: %v", got)
	}
	require.Equal(t, []string{"create "}, p.happened(), "nothing is made while the old client is used")
	release()
	got := <-answered
	require.NoError(t, got.err)
	require.NotEqual(t, before, got.id)
	require.Equal(t, []string{"create ", "destroy ", "create two"}, p.happened())

	// The same answer again, and no answer, are the client that runs. Another answer is not.
	for _, accepted := range []string{"two", ""} {
		again, startErr := p.start(t.Context(), accepted)
		require.NoError(t, startErr)
		require.Equal(t, got.id, again)
	}
	other, err := p.start(t.Context(), "three")
	require.NoError(t, err)
	require.NotEqual(t, got.id, other)
	require.Equal(t, []string{"create ", "destroy ", "create two", "destroy two", "create three"}, p.happened())
}

// A teardown that fails leaves no client behind that a start with an answer would take.
func TestAStartWithAnAnswerGoesOnWhereTheTeardownFails(t *testing.T) {
	p := newAnsweredPlugin(t)
	p.destroy = errors.New("the client would not close")
	_, err := p.start(t.Context(), "")
	require.NoError(t, err)

	// The start's own teardown.
	second, err := p.start(t.Context(), "two")
	require.NoError(t, err)
	require.Equal(t, []string{"create ", "destroy ", "create two"}, p.happened())

	// The host's stop.
	_, err = p.StopConnection(t.Context(), "a")
	require.Error(t, err)
	third, err := p.start(t.Context(), "three")
	require.NoError(t, err)
	require.NotEqual(t, second, third)
}

func TestAStartWithoutANameWaitsForTheNewClient(t *testing.T) {
	p := newAnsweredPlugin(t)
	_, err := p.start(t.Context(), "")
	require.NoError(t, err)
	_, release := p.use(t)
	answered := p.startAside(t.Context(), "two")
	p.awaitPending(t)

	// Nothing is lent meanwhile, and whoever asks is not kept waiting: the old client's teardown may be the one that asks.
	err = p.WithClient(t.Context(), AccessRoute{Connection: "a"}, func(context.Context, *string) error { return nil })
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))

	plain := p.startAside(t.Context(), "")
	release()
	got, other := <-answered, <-plain
	require.NoError(t, got.err)
	require.NoError(t, other.err)
	require.Equal(t, got.id, other.id)
	require.Equal(t, []string{"create ", "destroy ", "create two"}, p.happened())
}

func TestAnswersAtOnceMakeOneClient(t *testing.T) {
	p := newAnsweredPlugin(t)
	before, err := p.start(t.Context(), "")
	require.NoError(t, err)
	ids := make([]string, 16)
	var starts sync.WaitGroup
	for i := range ids {
		starts.Go(func() {
			id, startErr := p.start(t.Context(), "two")
			assert.NoError(t, startErr)
			ids[i] = id
		})
	}
	starts.Wait()
	require.NotEqual(t, before, ids[0])
	for _, id := range ids {
		require.Equal(t, ids[0], id)
	}
	require.Equal(t, []string{"create ", "destroy ", "create two"}, p.happened())
}

func TestAStartThatIsUnderWayWithoutTheAnswerGivesWay(t *testing.T) {
	p := newAnsweredPlugin(t)
	making := make(chan struct{})
	p.create = func(ctx context.Context, accepted string) error {
		if accepted != "" {
			return nil
		}
		close(making)
		<-ctx.Done()
		return ctx.Err()
	}
	plain := p.startAside(t.Context(), "")
	<-making
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := p.start(ctx, "two")
	require.NoError(t, err)
	require.Equal(t, "CANCELLED", ErrorCode((<-plain).err))
	require.Equal(t, []string{"create ", "create two"}, p.happened())
}

func TestAStopWhileTheOldClientEndsMakesNone(t *testing.T) {
	p := newAnsweredPlugin(t)
	_, err := p.start(t.Context(), "")
	require.NoError(t, err)
	_, release := p.use(t)
	answered := p.startAside(t.Context(), "two")
	p.awaitPending(t)

	stopped := make(chan error, 1)
	go func() {
		_, stopErr := p.StopConnection(t.Context(), "a")
		stopped <- stopErr
	}()
	require.Eventually(t, func() bool {
		status, statusErr := p.GetConnectionStatus(t.Context(), "a")
		return statusErr == nil && status.Status == types.ConnectionStatusDisconnected
	}, 5*time.Second, time.Millisecond)
	select {
	case err = <-stopped:
		t.Fatalf("stopped while the old client is used: %v", err)
	default:
	}
	release()
	require.NoError(t, <-stopped)
	require.Equal(t, "CANCELLED", ErrorCode((<-answered).err))
	require.Equal(t, []string{"create ", "destroy "}, p.happened())
}

// Lifecycle.Reached may not hear its context. It keeps the client that it was given, also when a newer one is on its
// way.
func TestReachedKeepsTheClientOfItsLease(t *testing.T) {
	p := newAnsweredPlugin(t)
	_, err := p.start(t.Context(), "")
	require.NoError(t, err)
	asking := make(chan struct{})
	p.cfg.Lifecycle.Reached = func(context.Context, *string) (string, error) {
		<-asking
		return "account", nil
	}
	answerReached := sync.OnceFunc(func() { close(asking) })
	t.Cleanup(answerReached)
	leased, client, done, err := p.lease(t.Context(), AccessRoute{Connection: "a"})
	require.NoError(t, err)
	done = sync.OnceFunc(done)
	t.Cleanup(done)
	answered := p.startAside(t.Context(), "two")
	select {
	case <-leased.Done():
	case got := <-answered:
		t.Fatalf("the start joined the client of before: %v", got)
	}

	_, err = p.reached(leased, client)
	require.Error(t, err, "its context has ended")
	done()
	require.Never(t, func() bool {
		return slices.Contains(p.happened(), "destroy ")
	}, 100*time.Millisecond, time.Millisecond, "the client was destroyed under Reached")
	answerReached()
	require.NoError(t, (<-answered).err)
	require.Equal(t, []string{"create ", "destroy ", "create two"}, p.happened())
}
