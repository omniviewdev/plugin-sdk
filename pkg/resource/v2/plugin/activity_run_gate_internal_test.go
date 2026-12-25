package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

type sentEvents struct {
	grpc.ServerStream
	ctx  context.Context
	sent []*resourcepb.ActionStreamEvent
}

func (s *sentEvents) Context() context.Context { return s.ctx }

func (s *sentEvents) SendMsg(m any) error {
	event, ok := m.(*resourcepb.ActionStreamEvent)
	if !ok {
		return errors.New("not an event")
	}
	s.sent = append(s.sent, event)
	return nil
}

func TestTheRunOfAnActionReachesOnlyAHostThatAnnouncedIt(t *testing.T) {
	presentation := resourcev2.ActivityPresentation{Title: "Drain node-14", Run: &resourcev2.ActivityRun{
		Items: []resourcev2.ActivityItem{
			{ID: "p", Title: "payments\tapi", State: resourcev2.ActivityBlocked, Reason: "Budget"},
		},
	}}
	for announced, want := range map[string]string{
		"": "", thisSDKAnnounces: "", withDuties: "payments api",
	} {
		stream := &sentEvents{ctx: announcing(announced)}
		s := &ancillaryServer{owner: &server{}}
		err := s.sendActionEvent(
			stream.ctx,
			stream,
			nil,
			&actionStreamSequence{ready: true},
			actionEventValidators{},
			sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
				Type:     sdkaction.EventProgress,
				Activity: &presentation,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		var got resourcev2.ActivityPresentation
		if err = json.Unmarshal(stream.sent[0].GetActivityJson(), &got); err != nil {
			t.Fatal(err)
		}
		title := ""
		if got.Run != nil {
			title = got.Run.Items[0].Title
		}
		if title != want || got.Title != presentation.Title {
			t.Errorf("announcing %q: sent %+v", announced, got)
		}
	}
	if presentation.Run.Items[0].Title != "payments\tapi" {
		t.Error("the provider's presentation was changed")
	}
}

// blockedEvents are the events of a drain whose one item is in state, with a second item that has no ID.
func blockedEvents(state resourcev2.ActivityState) []receiptTestEvent {
	progress := progressEvent("working")
	progress.Activity = &resourcev2.ActivityPresentation{Title: "Drain", Run: &resourcev2.ActivityRun{
		Items: []resourcev2.ActivityItem{
			{ID: "p", Title: "payments", State: state}, {Title: "no ID", State: resourcev2.ActivityFailed},
			{ID: "r", Title: "link", State: resourcev2.ActivityDone, Resource: &resourcev2.ResourceReference{}},
		},
	}}
	return []receiptTestEvent{readyEvent(), progress, completeEvent("done")}
}

// A bad detail of what is shown ended the stream after ready, and the handler could be stopped in the middle of a
// write.
func TestABadItemOfARunNeverEndsTheAction(t *testing.T) {
	for name, state := range map[string]resourcev2.ActivityState{
		"an item without an ID": resourcev2.ActivityBlocked, "and a state there is not": "exploded",
	} {
		t.Run(name, func(t *testing.T) {
			stopped := make(chan error, 1)
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- receiptTestEvent) error {
					err := emitAll(ctx, out, blockedEvents(state)...)
					stopped <- err
					return err
				},
			})
			c.Announce(resourcev2.FeatureActivityRun)
			request := scriptedRequest("stream", "")
			out := make(chan receiptTestEvent, 8)
			if err := c.StreamAction(acceptedCatalogContext(t.Context(), t, c, request.Route), request, out); err != nil {
				t.Fatalf("the picture ended the action: %v", err)
			}
			if err := <-stopped; err != nil {
				t.Fatalf("the handler was stopped: %v", err)
			}
			<-out
			progress, complete := <-out, <-out
			if complete.Type != sdkaction.EventComplete {
				t.Fatalf("the last event is %q", complete.Type)
			}
			if progress.Activity == nil || progress.Activity.Run == nil || progress.Activity.Run.MoreItems == 0 {
				t.Fatalf("the host was given %+v", progress.Activity)
			}
		})
	}
}

// eventStream is of a plugin that sends one event with a run, whatever it was told.
type eventStream struct {
	grpc.ClientStream
	payload []byte
}

func (s *eventStream) RecvMsg(m any) error {
	e, ok := m.(*envelope)
	if !ok {
		return errors.New("not an envelope")
	}
	event, ok := e.message.(*resourcepb.ActionStreamEvent)
	if !ok {
		return errors.New("not an event")
	}
	event.Version, event.Type, event.ActivityJson = contract.ResourceWire, string(sdkaction.EventReady), s.payload
	return nil
}

// Whatever a plugin of another making sends, an event reaches the host with a run that it can show, or without one.
func TestWhatIsInARunNeverRefusesAnEvent(t *testing.T) {
	const good = `{"items":[{"id":"p","title":"payments","state":"blocked"}]}`
	for name, tc := range map[string]struct {
		run   string
		keeps bool
		want  bool
	}{
		"a host that said nothing":  {good, false, false},
		"a host that shows runs":    {good, true, true},
		"a state of a later SDK":    {`{"items":[{"id":"p","title":"payments","state":"paused"}]}`, true, true},
		"another shape":             {`[1]`, true, false},
		"an item without an ID":     {`{"items":[{"title":"payments","state":"done"}]}`, true, true},
		"unasked, and another form": {`[1]`, false, false},
	} {
		client := NewClient(nil)
		if tc.keeps {
			client.Announce(resourcev2.FeatureActivityRun)
		}
		stream := &eventStream{payload: []byte(`{"title":"Drain","run":` + tc.run + `}`)}
		event, err := client.receiveActionEvent(stream, &actionStreamSequence{}, actionEventValidators{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if event.Activity == nil || event.Activity.Title != "Drain" || (event.Activity.Run != nil) != tc.want {
			t.Errorf("%s: the host was given %+v", name, event.Activity)
		}
	}
}

// answeringConn is a plugin that answers with members whatever the host announced.
type answeringConn struct {
	grpc.ClientConnInterface
	json      []byte
	announced []string
}

func (c *answeringConn) Invoke(ctx context.Context, _ string, _, out any, _ ...grpc.CallOption) error {
	md, _ := metadata.FromOutgoingContext(ctx)
	c.announced = md.Get(featureExtensionsMetadata)
	e, ok := out.(*envelope)
	if !ok {
		return errors.New("not an envelope")
	}
	switch v := e.message.(type) {
	case *resourcepb.AncillaryResponse:
		v.Version, v.Result = contract.ResourceWire, &resourcepb.AncillaryResponse_Json{Json: c.json}
	case *resourcepb.Response:
		v.Version = contract.ResourceWire
		v.Result = &resourcepb.Response_Connection{Connection: &resourcepb.ConnectionOutput{ConnectionJson: c.json}}
	}
	return nil
}

// connectionsStream sends one list of connections and ends.
type connectionsStream struct {
	grpc.ClientStream
	json []byte
}

func (*connectionsStream) SendMsg(any) error { return nil }
func (*connectionsStream) CloseSend() error  { return nil }

func (s *connectionsStream) RecvMsg(m any) error {
	if s.json == nil {
		return io.EOF
	}
	e, ok := m.(*envelope)
	if !ok {
		return errors.New("not an envelope")
	}
	event, ok := e.message.(*resourcepb.ConnectionStreamEvent)
	if !ok {
		return errors.New("not connections")
	}
	event.Version, event.ConnectionsJson, s.json = contract.ResourceWire, s.json, nil
	return nil
}

func (c *answeringConn) NewStream(
	context.Context, *grpc.StreamDesc, string, ...grpc.CallOption,
) (grpc.ClientStream, error) {
	return &connectionsStream{json: c.json}, nil
}

// Each part of a host names the duty it does, where it does it.
func TestASecondAnnounceAddsToTheFirst(t *testing.T) {
	client := NewClient(nil)
	client.Announce(resourcev2.FeatureActivityRun)
	client.Announce(resourcev2.FeatureActivityRun)
	client.Announce(resourcev2.FeatureConnectionTarget)
	md, _ := metadata.FromOutgoingContext(client.announced(t.Context()))
	sent := md.Get(featureExtensionsMetadata)
	if !announcedIn(sent, resourcev2.FeatureActivityRun) || !announcedIn(sent, resourcev2.FeatureConnectionTarget) ||
		announcedIn(sent, resourcev2.FeatureActionFormHints) {
		t.Fatalf("sent %v", sent)
	}
	if n := strings.Count(strings.Join(sent, ","), string(resourcev2.FeatureActivityRun)); n != 1 {
		t.Fatalf("activityRun is named %d times", n)
	}
}

// A host that only raises its SDK says nothing of what it must do, and is given none of the members that ask for it.
//
//nolint:gocognit // One table over the two answers of a host.
func TestAMemberThatGivesAHostADutyReachesOnlyOneThatAnnouncedIt(t *testing.T) {
	for _, feature := range dutyFeatures {
		if slices.Contains(extensionFeatures, feature) {
			t.Errorf("the SDK announces %s for every host", feature)
		}
	}
	for _, says := range []bool{false, true} {
		conn := &answeringConn{}
		client := NewClient(conn)
		if says {
			client.Announce(append(slices.Clone(dutyFeatures), "nonsense")...)
		}
		conn.json = []byte(`[{"id":"a","name":"A","target":"sha256:x"}]`)
		loaded, err := client.LoadConnections(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		listed, err := client.ListConnections(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if (loaded[0].Target != "") != says || (listed[0].Target != "") != says {
			t.Errorf("announced %v: Target %q and %q", says, loaded[0].Target, listed[0].Target)
		}
		watched := make(chan []types.Connection, 1)
		if err = client.WatchConnections(t.Context(), watched); err != nil {
			t.Fatal(err)
		}
		if got := (<-watched)[0].Target; (got != "") != says {
			t.Errorf("announced %v: watched Target %q", says, got)
		}
		conn.json, err = json.Marshal([]sdkaction.Descriptor{{
			ID: "scale", Label: "Scale", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite, FormState: "read-scale",
			ParamsSchema: &sdkaction.Schema{
				Properties: map[string]sdkaction.SchemaProperty{
					"force": {Type: sdkaction.SchemaBoolean, Title: "Force"},
				},
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		offered, err := client.GetActions(t.Context(), resourcev2.AccessRoute{Connection: "c"}, "opaque/type")
		if err != nil {
			t.Fatal(err)
		}
		if (offered[0].FormState != "") != says {
			t.Errorf("announced %v: FormState %q", says, offered[0].FormState)
		}
		for _, feature := range dutyFeatures {
			if announcedIn(conn.announced, feature) != says {
				t.Errorf("announced %v: sent %v", says, conn.announced)
			}
		}
		if announcedIn(conn.announced, "nonsense") || !announcedIn(conn.announced, resourcev2.FeatureAgentValues) {
			t.Errorf("sent %v", conn.announced)
		}
	}
}
