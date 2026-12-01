package logsv2

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func okResolve(*types.PluginContext, ResolveRequest) (*ResolveResult, error) {
	return &ResolveResult{}, nil
}

func okOpen(*types.PluginContext, OpenRequest) (io.ReadCloser, error) { return nil, nil }

func TestNewManagerRefusesAnIncompleteRegistration(t *testing.T) {
	valid := func() ManagerConfig {
		return ManagerConfig{
			Logger:    logging.NewNop(),
			Resources: map[string]LogResource{"workload": {Resolve: okResolve}},
			Kinds:     map[string]SourceKind{"container": {Open: okOpen}},
		}
	}
	if _, err := NewManager(valid()); err != nil {
		t.Fatalf("a complete registration was refused: %v", err)
	}
	cases := map[string]func(*ManagerConfig){
		"a resource without a resolver": func(c *ManagerConfig) { c.Resources["workload"] = LogResource{} },
		"a kind that cannot open":       func(c *ManagerConfig) { c.Kinds["container"] = SourceKind{} },
		"an empty resource key":         func(c *ManagerConfig) { c.Resources[""] = LogResource{Resolve: okResolve} },
		"an empty kind key":             func(c *ManagerConfig) { c.Kinds[""] = SourceKind{Open: okOpen} },
		"a dimension without a key": func(c *ManagerConfig) {
			c.Resources["workload"] = LogResource{Resolve: okResolve, Dimensions: []SourceDimension{{}}}
		},
		"a dimension twice": func(c *ManagerConfig) {
			c.Resources["workload"] = LogResource{Resolve: okResolve, Dimensions: []SourceDimension{{Key: "pod"}, {Key: "pod"}}}
		},
		"an unknown option": func(c *ManagerConfig) {
			c.Resources["workload"] = LogResource{Resolve: okResolve, Options: []LogOption{{Kind: 99}}}
		},
		"an option twice": func(c *ManagerConfig) {
			c.Resources["workload"] = LogResource{Resolve: okResolve, Options: []LogOption{{Kind: OptionTail}, {Kind: OptionTail}}}
		},
		"a negative ceiling": func(c *ManagerConfig) {
			c.Resources["workload"] = LogResource{Resolve: okResolve, LimitCeiling: -1}
		},
	}
	for name, mutate := range cases {
		cfg := valid()
		mutate(&cfg)
		if _, err := NewManager(cfg); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s: got %v, want INVALID_REQUEST", name, err)
		}
	}
}

func TestGetSupportedResourcesReportsEveryKindWithItsDimensionsCeilingAndOptions(t *testing.T) {
	r := newRig(t, nil, withCeiling(40))
	got, err := r.m.GetSupportedResources(r.pctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Resource != "workload" || got[0].LimitCeiling != 40 {
		t.Fatalf("resources %+v", got)
	}
	if want := []string{"pod", "container", "node"}; !slices.Equal(dimensionKeys(got[0].Dimensions), want) {
		t.Fatalf("dimensions %v, want %v", got[0].Dimensions, want)
	}
	if len(got[0].Options) != 3 || got[0].Options[1].Kind != OptionPrevious || got[0].Options[1].Label != "Previous container" {
		t.Fatalf("options %+v", got[0].Options)
	}
	// A resource that declares no ceiling gets the SDK's.
	r = newRig(t, nil)
	if got, _ = r.m.GetSupportedResources(r.pctx()); got[0].LimitCeiling != SDKLimitCeiling {
		t.Fatalf("ceiling %d, want %d", got[0].LimitCeiling, SDKLimitCeiling)
	}
}

func dimensionKeys(dims []SourceDimension) []string {
	out := make([]string, len(dims))
	for i, d := range dims {
		out[i] = d.Key
	}
	return out
}

func TestCreateSessionTakesExactlyOneOrigin(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	for name, origins := range map[string][]SourceOrigin{
		"none": nil,
		"two":  {{ResourceKey: "workload", ResourceID: "w1"}, {ResourceKey: "workload", ResourceID: "w2"}},
	} {
		_, err := r.m.CreateSession(r.pctx(), CreateSessionOptions{Origins: origins})
		if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s origins: got %v, want INVALID_REQUEST", name, err)
		}
	}
	if sessions, _ := r.m.ListSessions(r.pctx()); len(sessions) != 0 {
		t.Fatalf("a refused session is held: %d", len(sessions))
	}
}

func TestCreateSessionRefusesAResourceKindWithoutLogs(t *testing.T) {
	r := newRig(t, nil)
	_, err := r.m.CreateSession(r.pctx(), CreateSessionOptions{Origins: []SourceOrigin{{ResourceKey: "other", ResourceID: "x"}}})
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("got %v, want UNSUPPORTED", err)
	}
}

func TestCreateSessionClampsTheLimitToTheResourceCeiling(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withCeiling(5))
	// The default limit is clamped like any other.
	for _, c := range []struct{ asked, want int32 }{{0, 5}, {3, 3}, {50, 5}} {
		s := r.start(withLimit(c.asked))
		if s.Summary.Limit != c.want || s.Summary.Ceiling != 5 {
			t.Errorf("asked %d: limit %d ceiling %d, want %d and 5", c.asked, s.Summary.Limit, s.Summary.Ceiling, c.want)
		}
		if err := r.m.CloseSession(r.pctx(), s.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.tryStart(withLimit(-1)); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a negative limit: %v", err)
	}
}

func TestCreateSessionReturnsASnapshotOfTheCatalog(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3, notDefault)})
	s := r.start()
	if s.Status == SessionEnded || len(s.Origins) != 1 || s.Origins[0].ResourceKey != "workload" {
		t.Fatalf("session %+v", s)
	}
	sum := s.Summary
	if known(sum.Total) != 3 || known(sum.Selected) != 2 || sum.Limit != DefaultLimit || sum.Ceiling != SDKLimitCeiling {
		t.Fatalf("summary %s limit %d ceiling %d", describeCounts(sum), sum.Limit, sum.Ceiling)
	}
	if len(s.Sources) != 3 {
		t.Fatalf("the snapshot lists %d sources, want the whole catalog of 3", len(s.Sources))
	}
	byID := map[string]SourceInfo{}
	for _, info := range s.Sources {
		byID[info.Ref.ID] = info
	}
	if !byID["a"].Selected || byID["c"].Selected || byID["c"].State != StateAvailable {
		t.Fatalf("selection in the snapshot: %+v", byID)
	}
}

func TestCreateSessionAskedToWatchOnlyWhenItFollows(t *testing.T) {
	for _, follow := range []bool{true, false} {
		r := newRig(t, []LogSource{src("a", 1)})
		r.start(withFollow(follow))
		r.mu.Lock()
		got := r.requests[0]
		r.mu.Unlock()
		if got.Watch != follow || got.Origin.ResourceKey != "workload" || got.Origin.ResourceID != "w1" {
			t.Errorf("follow %v: resolver asked %+v", follow, got)
		}
	}
}

func TestCreateSessionFailsWithTheResolversErrorAndLeavesNothingBehind(t *testing.T) {
	r := newRig(t, nil)
	r.failWith = resourcev2.NewError("FORBIDDEN", "No access.")
	_, err := r.tryStart()
	if resourcev2.ErrorCode(err) != "FORBIDDEN" {
		t.Fatalf("got %v, want FORBIDDEN", err)
	}
	if sessions, _ := r.m.ListSessions(r.pctx()); len(sessions) != 0 {
		t.Fatalf("a failed session is held: %d", len(sessions))
	}
}

func TestCreateSessionUsesTheIDItIsGivenAndRefusesItTwice(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	const id = "7b6e1a52-3f0c-4f6a-9d65-5b0b4a1f2c11"
	s, err := r.m.CreateSession(r.pctx(), CreateSessionOptions{
		SessionID: id, Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1"}},
	})
	if err != nil || s.ID != id {
		t.Fatalf("session %v %v", s, err)
	}
	_, err = r.m.CreateSession(r.pctx(), CreateSessionOptions{
		SessionID: id, Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1"}},
	})
	if resourcev2.ErrorCode(err) != "CONFLICT" {
		t.Fatalf("a second session with the same ID: %v", err)
	}
	_, err = r.m.CreateSession(r.pctx(), CreateSessionOptions{
		SessionID: "not-a-uuid", Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1"}},
	})
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a session ID that is not a UUID: %v", err)
	}
}

func TestUpdateSelectionReturnsTheAppliedRevisionAndLimit(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)}, withCeiling(10))
	s := r.start(withLimit(4))
	first, err := r.m.UpdateSelection(r.pctx(), s.ID, SourceSelection{Include: []SourceRef{{ID: "a"}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision <= s.Summary.Revision || first.Limit != 4 {
		t.Fatalf("first update %+v after revision %d", first, s.Summary.Revision)
	}
	same, err := r.m.UpdateSelection(r.pctx(), s.ID, SourceSelection{Include: []SourceRef{{ID: "a"}}}, 0)
	if err != nil || same.Revision != first.Revision {
		t.Fatalf("an update that changes nothing moved the revision: %+v %v", same, err)
	}
	raised, err := r.m.UpdateSelection(r.pctx(), s.ID, SourceSelection{Include: []SourceRef{{ID: "a"}}}, 999)
	if err != nil || raised.Limit != 10 || raised.Revision <= same.Revision {
		t.Fatalf("a raised limit: %+v %v", raised, err)
	}
	if got := r.snapshot().Summary; got.Revision != raised.Revision || got.Limit != 10 || known(got.Selected) != 1 {
		t.Fatalf("summary after the updates %s revision %d limit %d", describeCounts(got), got.Revision, got.Limit)
	}
}

func TestUpdateSelectionRefusesWhatCannotBeApplied(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	if _, err := r.m.UpdateSelection(r.pctx(), "missing", SourceSelection{}, 0); resourcev2.ErrorCode(err) != "NOT_FOUND" {
		t.Errorf("an unknown session: %v", err)
	}
	if _, err := r.m.UpdateSelection(r.pctx(), s.ID, SourceSelection{}, -1); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Errorf("a negative limit: %v", err)
	}
	refs := make([]SourceRef, MaxSelectionRefs+1)
	for i := range refs {
		refs[i] = SourceRef{ID: string(rune(0x100 + i))}
	}
	if _, err := r.m.UpdateSelection(r.pctx(), s.ID, SourceSelection{Include: refs}, 0); resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Errorf("a selection of %d refs: %v", len(refs), err)
	}
	if got := known(r.snapshot().Summary.Selected); got != 1 {
		t.Errorf("a refused update changed the selection: %d selected", got)
	}
}

func TestCloseSessionForgetsTheSession(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	if err := r.m.CloseSession(r.pctx(), s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.GetSession(r.pctx(), s.ID); resourcev2.ErrorCode(err) != "NOT_FOUND" {
		t.Errorf("a closed session is still held: %v", err)
	}
	if err := r.m.CloseSession(r.pctx(), s.ID); resourcev2.ErrorCode(err) != "NOT_FOUND" {
		t.Errorf("closing twice: %v", err)
	}
	if _, err := r.m.UpdateSelection(r.pctx(), s.ID, SourceSelection{}, 0); resourcev2.ErrorCode(err) != "NOT_FOUND" {
		t.Errorf("updating a closed session: %v", err)
	}
}

func TestAManagerThatIsClosedTakesNoSession(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.m.Close()
	_, err := r.tryStart()
	if resourcev2.ErrorCode(err) != "CONNECTION_ERROR" {
		t.Fatalf("got %v, want CONNECTION_ERROR", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal("a closed manager answers with a cancellation")
	}
}

// One stream carries the output of every session: a second reader of the same output would take
// frames from the first, and the end of either would close the sessions of both.
func TestASecondStreamIsRefusedWhileOneIsOpenAndTheFirstIsNotTouchedByIt(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	r.waitState("a", StateStreaming)
	ctx, cancel := context.WithCancel(context.Background())
	out, err := r.m.Stream(ctx, make(chan StreamInput))
	if resourcev2.ErrorCode(err) != "CONFLICT" || out != nil {
		t.Fatalf("a second stream: %v, output %v; want CONFLICT", err, out)
	}
	cancel() // the end of the refused stream is nothing to the sessions of the first
	r.sync()
	if _, err := r.m.GetSession(r.pctx(), s.ID); err != nil {
		t.Fatalf("the sessions of the first stream were closed: %v", err)
	}
}

func TestAStreamMayOpenOnceTheOneBeforeItHasEnded(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	r.cancelStream()
	r.pollUntil("the sessions to be closed", func() bool {
		_, err := r.m.GetSession(r.pctx(), s.ID)
		return err != nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := r.m.Stream(ctx, make(chan StreamInput)); err != nil {
		t.Fatalf("a stream after the end of the first: %v", err)
	}
	// A stream whose context has ended is over, even before its input loop has noticed.
	cancel()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if _, err := r.m.Stream(ctx2, make(chan StreamInput)); err != nil {
		t.Fatalf("a stream after one whose context ended: %v", err)
	}
}

// ListSessions is not paged, and a snapshot lists up to a limit plus a hundred sources: a reply
// that held the sources of every session would grow with the sessions, and fail as a whole once it
// passed the wire limit. It carries the session, its options and its counts; the sources of a
// session are what GetSession and ListSources give.
func TestListSessionsLeavesOutTheSourcesAndGetSessionKeepsThem(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("c", 3, notDefault)})
	live := r.start(withLimit(1))
	r.waitStreams("a", 1)
	finished := r.start(withLimit(1), withFollow(false))
	r.waitStreams("a", 2).End(nil) // the second stream is the one of the session that does not follow
	r.waitEvent("the end of the session", EventSessionEnded, 1)

	all, err := r.m.ListSessions(r.pctx())
	if err != nil || len(all) != 2 {
		t.Fatalf("sessions %d, %v", len(all), err)
	}
	for _, listed := range all {
		if len(listed.Sources) != 0 {
			t.Errorf("session %s is listed with %d sources", listed.ID, len(listed.Sources))
		}
		if listed.Status == 0 || known(listed.Summary.Total) != 2 || listed.Summary.Limit != 1 || len(listed.Origins) != 1 {
			t.Errorf("session %s is listed without its counts: %+v", listed.ID, listed)
		}
	}
	for name, id := range map[string]string{"a live session": live.ID, "an ended session": finished.ID} {
		got, err := r.m.GetSession(r.pctx(), id)
		if err != nil || len(got.Sources) != 2 {
			t.Errorf("GetSession of %s: %d sources, %v", name, len(got.Sources), err)
		}
	}
	if finishedAgain, _ := r.m.GetSession(r.pctx(), finished.ID); finishedAgain.Status != SessionEnded {
		t.Fatalf("the second session is %v, want ended", finishedAgain.Status)
	}
}
