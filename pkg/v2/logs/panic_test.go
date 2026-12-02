package logsv2

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Plugin code runs on goroutines the SDK started: a panic in it fails the source it served, and
// never ends the plugin process.

// readPanics is a stream whose read panics.
type readPanics struct{}

func (readPanics) Read([]byte) (int, error) { panic("read boom") }
func (readPanics) Close() error             { return nil }

// closePanics is a stream that blocks until it is closed, and whose close panics.
type closePanics struct{ *fakeStream }

func (c closePanics) Close() error {
	_ = c.fakeStream.Close()
	panic("close boom")
}

// failedWithAFixedMessage checks that a source failed for good, with the class INTERNAL and a
// message that says nothing of the panic, and that it was opened opens times and no more.
func failedWithAFixedMessage(t *testing.T, r *rig, id string, opens int) {
	t.Helper()
	r.waitState(id, StateFailed)
	info := r.info(id)
	if info.FailureCode != "INTERNAL" || info.FailureMessage == "" || strings.Contains(info.FailureMessage, "boom") {
		t.Fatalf("%s failed with %q %q", id, info.FailureCode, info.FailureMessage)
	}
	r.advance(time.Hour)
	if n := len(r.kind.opened(id)); n != opens {
		t.Fatalf("%s was opened %d times, want %d: a source that panicked is not tried again", id, n, opens)
	}
}

func TestAPanicInOpenFailsTheSourceAndLeavesTheOthersStreaming(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		if req.Ref.ID == "a" {
			panic("open boom")
		}
		return nil, nil
	}
	r.start()
	failedWithAFixedMessage(t, r, "a", 1)
	r.waitState("b", StateStreaming)
	if got := r.rec.texts("a"); len(got) != 1 || !strings.HasPrefix(got[0], "failed: INTERNAL") {
		t.Fatalf("lines of a: %q", got)
	}
}

func TestAPanicWhileReadingFailsTheSource(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		if req.Ref.ID == "a" {
			return readPanics{}, nil
		}
		return nil, nil
	}
	r.start()
	failedWithAFixedMessage(t, r, "a", 1)
	r.waitState("b", StateStreaming)
}

func TestAPanicInTheCountOfAReplayFailsTheSource(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { panic("count boom") }
	r.start(withReplayMarkers())
	failedWithAFixedMessage(t, r, "a", 0) // the count came before the opening
	if n := r.kind.replayCalled("a"); n != 1 {
		t.Fatalf("the count was asked %d times", n)
	}
}

// A close that panics when the source is stopped is the plugin's fault and no one else's: the
// source is stopped as it was asked, and the session goes on.
func TestAPanicInTheCloseOfAStreamThatIsStoppedDoesNotEndThePlugin(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		if req.Ref.ID == "a" {
			return closePanics{newFakeStream(r.sig)}, nil
		}
		return nil, nil
	}
	r.start()
	r.waitState("a", StateStreaming)
	r.waitState("b", StateStreaming)
	r.updateSelection(SourceSelection{Rules: []SourceRule{{Text: "b"}}}, 0) // a is turned off
	r.waitState("a", StateAvailable)
	r.sync()
	if got := r.holders(); got != 1 {
		t.Fatalf("%d sources hold a slot, want b alone", got)
	}
}

func TestAPanicInAResolverIsAnInternalErrorOfTheCreationAndLeavesNothingBehind(t *testing.T) {
	m, err := NewManager(ManagerConfig{
		Logger: logging.NewNop(),
		Resources: map[string]LogResource{"workload": {
			Resolve: func(*types.PluginContext, ResolveRequest) (*ResolveResult, error) { panic("resolve boom") },
		}},
		Kinds: map[string]SourceKind{"container": {Open: okOpen}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	pc := types.NewPluginContext(context.Background(), "log", nil, nil, nil)
	_, err = m.CreateSession(pc, CreateSessionOptions{Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1"}}})
	if got := resourcev2.ErrorCode(err); got != "INTERNAL" || strings.Contains(err.Error(), "boom") {
		t.Fatalf("got %v, want INTERNAL without the panic", err)
	}
	if sessions, _ := m.ListSessions(pc); len(sessions) != 0 {
		t.Fatalf("a failed creation is held: %d sessions", len(sessions))
	}
}
