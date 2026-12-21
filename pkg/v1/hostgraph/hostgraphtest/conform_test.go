package hostgraphtest_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// recordedConformance is the test that Conform is given when a test asks which golden reads a host fails: it keeps the
// name of each case that Conform reports, which is the name that each report begins with, and leaves the failures of
// the watches (which stop the test) to the real test.
type recordedConformance struct {
	testing.TB
	mu     sync.Mutex
	failed map[string]string
}

func (r *recordedConformance) Errorf(format string, args ...any) {
	report := fmt.Sprintf(format, args...)
	name, _, _ := strings.Cut(report, ":")
	r.mu.Lock()
	r.failed[name] = report
	r.mu.Unlock()
}

// answerChange changes an answer on its way back from the host, knowing the request it answers.
type answerChange func(request, response proto.Message)

// habits is a connection to the double that changes the answers on their way back, as a host that has other habits than
// the double would give them.
type habits struct {
	grpc.ClientConnInterface
	change answerChange
}

func (c *habits) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if err := c.ClientConnInterface.Invoke(ctx, method, args, reply, opts...); err != nil {
		return err
	}
	request, _ := args.(proto.Message)
	response, _ := reply.(proto.Message)
	c.change(request, response)
	return nil
}

// conformWith holds a host that answers as the double does, with its habits, to the golden reads. It returns the cases
// that the host fails, each with what Conform reported of it.
func conformWith(t *testing.T, loose bool, change answerChange) map[string]string {
	t.Helper()
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	recorded := &recordedConformance{TB: t, failed: make(map[string]string)}
	hostgraphtest.Conform(recorded, &habits{ClientConnInterface: host.Conn(), change: change}, loose, host)
	return recorded.failed
}

// stretches calls change with each stretch of items that is at one instant.
func stretches[T any](items []T, instant func(T) *timestamppb.Timestamp, change func([]T)) {
	for start := 0; start < len(items); {
		stop := start + 1
		for stop < len(items) && instant(items[stop]).AsTime().Equal(instant(items[start]).AsTime()) {
			stop++
		}
		change(items[start:stop])
		start = stop
	}
}

// reverseEdges lists the edges of a neighbourhood the other way round.
func reverseEdges(_, response proto.Message) {
	if answer, ok := response.(*pb.NeighbourhoodResponse); ok {
		slices.Reverse(answer.GetEdges())
	}
}

// reverseInstants lists the changes of one kind that share an instant the other way round, and keeps the instants in
// their order.
func reverseInstants(_, response proto.Message) {
	if answer, ok := response.(*pb.ChangesResponse); ok {
		stretches(answer.GetNodes(), (*pb.NodeChange).GetAt, slices.Reverse)
		stretches(answer.GetEdges(), (*pb.EdgeChange).GetAt, slices.Reverse)
		stretches(answer.GetRuns(), (*pb.ChangeRun).GetAt, slices.Reverse)
	}
}

// shiftInstants gives every instant of an answer another value, as a reference history that cannot reproduce the
// commit instants of the golden reads does.
func shiftInstants(message protoreflect.Message) {
	fields := message.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if !message.Has(field) || field.Kind() != protoreflect.MessageKind || field.IsMap() {
			continue
		}
		value := message.Get(field)
		if field.IsList() {
			for j := range value.List().Len() {
				shiftInstants(value.List().Get(j).Message())
			}
			continue
		}
		if stamp, ok := value.Message().Interface().(*timestamppb.Timestamp); ok {
			stamp.Seconds += int64(time.Hour / time.Second)
			continue
		}
		shiftInstants(value.Message())
	}
}

// stampOneByOne gives the changes of an answer instants of the host's own, one for each change in the order it lists
// them, as a reference history that stamps each change as it records it does.
func stampOneByOne(_, response proto.Message) {
	answer, ok := response.(*pb.ChangesResponse)
	if !ok {
		return
	}
	at := func(i int) *timestamppb.Timestamp {
		return timestamppb.New(hostgraphtest.Epoch().Add(time.Duration(i) * time.Microsecond))
	}
	for i, change := range answer.GetNodes() {
		change.At = at(i)
	}
	for i, change := range answer.GetEdges() {
		change.At = at(i)
	}
	for i, change := range answer.GetRuns() {
		change.At = at(i)
	}
}

func TestConformDoesNotHoldAHostToAnOrderTheContractDoesNotGive(t *testing.T) {
	for name, tc := range map[string]struct {
		loose  bool
		change answerChange
	}{
		"edges of a neighbourhood the other way round": {false, reverseEdges},
		"changes of one instant the other way round":   {false, reverseInstants},
		"both, with instants of the host's own": {true, func(request, response proto.Message) {
			reverseEdges(request, response)
			reverseInstants(request, response)
			shiftInstants(response.ProtoReflect())
		}},
		"changes that the host stamps one by one": {true, func(request, response proto.Message) {
			reverseInstants(request, response)
			stampOneByOne(request, response)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, conformWith(t, tc.loose, tc.change))
		})
	}
}

func TestConformDoesNotHoldAHostToAnIncarnationItIsNotAskedFor(t *testing.T) {
	failed := conformWith(t, false, func(_, response proto.Message) {
		const incarnation = "another-object"
		switch answer := response.(type) {
		case *pb.ChangesResponse:
			for _, edge := range answer.GetEdges() {
				edge.GetSource().GetReference().Incarnation = proto.String(incarnation)
				edge.GetTarget().GetReference().Incarnation = proto.String(incarnation)
			}
		case *pb.FindResponse:
			for _, match := range answer.GetMatches() {
				match.GetResource().GetReference().Incarnation = proto.String(incarnation)
			}
		}
	})
	require.Empty(t, failed)
}

// The answers below each differ from the golden one in what the contract gives. Conform tells every one of them, even
// where the answer holds the same members in another order.

func moveAChangeToAnotherInstant(_, response proto.Message) {
	if answer, ok := response.(*pb.ChangesResponse); ok && len(answer.GetNodes()) > 2 {
		slices.Reverse(answer.GetNodes())
	}
}

func swapTheInstantsOfTwoRuns(_, response proto.Message) {
	if answer, ok := response.(*pb.ChangesResponse); ok && len(answer.GetRuns()) == 2 {
		slices.Reverse(answer.GetRuns())
	}
}

func readEdgesTheOtherWay(_, response proto.Message) {
	if answer, ok := response.(*pb.NeighbourhoodResponse); ok {
		for _, edge := range answer.GetEdges() {
			edge.Source, edge.Target = edge.GetTarget(), edge.GetSource()
		}
		slices.Reverse(answer.GetEdges())
	}
}

func changeTheRelationshipOfAnEdge(_, response proto.Message) {
	if answer, ok := response.(*pb.NeighbourhoodResponse); ok && len(answer.GetEdges()) != 0 {
		answer.GetEdges()[0].Type = "uses"
	}
}

func dropAnEdge(_, response proto.Message) {
	if answer, ok := response.(*pb.NeighbourhoodResponse); ok && len(answer.GetEdges()) != 0 {
		answer.Edges = answer.GetEdges()[1:]
	}
}

func forgetTheIncarnationOfNodeChanges(_, response proto.Message) {
	if answer, ok := response.(*pb.ChangesResponse); ok {
		for _, change := range answer.GetNodes() {
			change.GetResource().GetReference().Incarnation = nil
		}
	}
}

func forgetTheIncarnationOfTheFirstNode(_, response proto.Message) {
	if answer, ok := response.(*pb.NeighbourhoodResponse); ok {
		answer.GetNodes()[0].GetResource().GetReference().Incarnation = nil
	}
}

func giveTheNeighboursOfADiffNoDepth(request, response proto.Message) {
	if _, diff := request.(*pb.DiffRequest); diff {
		if answer, ok := response.(*pb.ChangesResponse); ok {
			for _, change := range answer.GetNodes() {
				change.Depth = 0
			}
		}
	}
}

func sayHowNodesStoodThen(request, response proto.Message) {
	if read, ok := request.(*pb.NeighbourhoodRequest); ok && read.GetAt() != nil {
		if answer, isAnswer := response.(*pb.NeighbourhoodResponse); isAnswer {
			for _, node := range answer.GetNodes() {
				node.State = "live"
			}
		}
	}
}

// runBackwards gives the first three changes of resources instants of the host's own that run backwards, as a host
// that lists them in no order of time does. They share an instant in the golden answer, which leaves them in any order.
func runBackwards(_, response proto.Message) {
	if answer, ok := response.(*pb.ChangesResponse); ok && len(answer.GetNodes()) >= 3 {
		for i, change := range answer.GetNodes()[:3] {
			change.At = timestamppb.New(hostgraphtest.Epoch().Add(time.Duration(3-i) * time.Microsecond))
		}
	}
}

// moveAnAdditionToItsRemoval stamps the addition of a resource with the instant of its removal, as a host that moves
// a change across the instant between them does. The changes keep their order, and so does the list of the instants.
func moveAnAdditionToItsRemoval(_, response proto.Message) {
	if answer, ok := response.(*pb.ChangesResponse); ok && len(answer.GetNodes()) == 3 {
		answer.GetNodes()[1].At = timestamppb.New(answer.GetNodes()[2].GetAt().AsTime())
	}
}

func TestConformStillHoldsAHostToWhatTheContractGives(t *testing.T) {
	for name, tc := range map[string]struct {
		failing string
		loose   bool
		change  answerChange
	}{
		"a change at another instant":            {"changes_populations", false, moveAChangeToAnotherInstant},
		"runs that swap their instants":          {"changes_populations", false, swapTheInstantsOfTwoRuns},
		"an edge that reads the other way":       {"neighbourhood_both", false, readEdgesTheOtherWay},
		"an edge of another relationship":        {"neighbourhood_down", false, changeTheRelationshipOfAnEdge},
		"an edge that is missing":                {"neighbourhood_down", false, dropAnEdge},
		"a node change with no incarnation":      {"changes_resource", false, forgetTheIncarnationOfNodeChanges},
		"a node with no incarnation":             {"neighbourhood_down", false, forgetTheIncarnationOfTheFirstNode},
		"a diff that gives a neighbour no depth": {"diff_widget", false, giveTheNeighboursOfADiffNoDepth},
		"a node that says how it stood then":     {"neighbourhood_at_first_commit", false, sayHowNodesStoodThen},
		"instants that run backwards":            {"changes_resource", true, runBackwards},
		"a change moved across an instant":       {"changes_populations", true, moveAnAdditionToItsRemoval},
	} {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, conformWith(t, tc.loose, tc.change), tc.failing)
		})
	}
}

// The answers of a test may share one resource, or one reference, between an edge end and a node: Mask forgets the
// incarnation of the end and leaves the other as it is.
func TestMaskLeavesWhatSharesAResourceWithAnEdgeEndAlone(t *testing.T) {
	reference := &resourcepb.ResourceReference{Incarnation: proto.String("shared")}
	shared := &pb.Resource{Reference: reference}
	changes := &pb.ChangesResponse{
		Nodes: []*pb.NodeChange{{Resource: shared}},
		Edges: []*pb.EdgeChange{{Source: shared, Target: &pb.Resource{Reference: reference}}},
		Runs:  []*pb.ChangeRun{{Run: &pb.RunChange{Links: []*pb.RunLink{{Resource: shared}}}}},
	}
	found := &pb.FindResponse{Matches: []*pb.Match{{Resource: shared}}}
	around := &pb.NeighbourhoodResponse{Nodes: []*pb.Node{{Resource: shared}}}
	hostgraphtest.Mask(changes, false)
	hostgraphtest.Mask(found, false)
	require.Empty(t, changes.GetEdges()[0].GetSource().GetReference().GetIncarnation())
	require.Empty(t, changes.GetEdges()[0].GetTarget().GetReference().GetIncarnation())
	require.Empty(t, found.GetMatches()[0].GetResource().GetReference().GetIncarnation())
	require.Equal(t, "shared", changes.GetNodes()[0].GetResource().GetReference().GetIncarnation())
	require.Equal(t, "shared", changes.GetRuns()[0].GetRun().GetLinks()[0].GetResource().GetReference().GetIncarnation())
	require.Equal(t, "shared", around.GetNodes()[0].GetResource().GetReference().GetIncarnation())
	require.Equal(t, "shared", reference.GetIncarnation())
}

func TestMaskForgetsTheIncarnationOfTheEndsOfAnEdgeChangeAndOfAMatchOnly(t *testing.T) {
	resource := func(incarnation string) *pb.Resource {
		return &pb.Resource{Reference: &resourcepb.ResourceReference{Incarnation: proto.String(incarnation)}}
	}
	changes := &pb.ChangesResponse{
		Nodes: []*pb.NodeChange{{Resource: resource("node")}},
		Edges: []*pb.EdgeChange{{Source: resource("end"), Target: resource("end")}},
		Runs:  []*pb.ChangeRun{{Run: &pb.RunChange{Links: []*pb.RunLink{{Resource: resource("link")}}}}},
	}
	found := &pb.FindResponse{Matches: []*pb.Match{{Resource: resource("match")}}}
	around := &pb.NeighbourhoodResponse{Nodes: []*pb.Node{{Resource: resource("node")}}}
	for _, message := range []proto.Message{changes, found, around} {
		hostgraphtest.Mask(message, false)
	}
	edge := changes.GetEdges()[0]
	require.Empty(t, edge.GetSource().GetReference().GetIncarnation())
	require.Empty(t, edge.GetTarget().GetReference().GetIncarnation())
	require.Empty(t, found.GetMatches()[0].GetResource().GetReference().GetIncarnation())
	require.Equal(t, "node", changes.GetNodes()[0].GetResource().GetReference().GetIncarnation())
	link := changes.GetRuns()[0].GetRun().GetLinks()[0]
	require.Equal(t, "link", link.GetResource().GetReference().GetIncarnation())
	require.Equal(t, "node", around.GetNodes()[0].GetResource().GetReference().GetIncarnation())
}
