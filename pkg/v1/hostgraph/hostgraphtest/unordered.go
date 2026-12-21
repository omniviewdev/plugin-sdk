package hostgraphtest

import (
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// The contract gives no order to two parts of an answer, so [Conform] compares each as a set:
//
//   - The edges of a neighbourhood. An edge names the two nodes it joins by their positions in the answer, so an edge
//     is told apart by the resources at its ends.
//   - The changes of one kind (resources, relationships or runs) that share an instant. The instants are those of the
//     golden answer, whatever the instants of the host are. A change that comes at another instant, or on the other
//     side of one, is still a difference.

// reading is the text of a message with what no two hosts share masked as [Mask] masks it, and with every run named
// alike: an entry is told apart by what it says of a run, and not by the name a host gave the run.
func reading(message proto.Message, loose bool) string {
	held := proto.Clone(message)
	mask(held.ProtoReflect(), loose, make(map[string]string))
	return text(held)
}

// unordered puts the parts of want and got that the contract does not order into one order, so that two answers that
// differ in nothing else are equal. It must run before [Mask]: the groups it sorts within are the instants of want,
// which Mask may remove, and Mask names the runs in the order that this leaves.
//
// It returns what it found wrong with the order of the changes that the sort would hide: the instants that the host
// gave them run backwards. Changes are in order of time whatever instants the golden answer gives them, and a
// comparison that leaves the instants out cannot see it.
func unordered(want, got proto.Message, loose bool) string {
	switch golden := want.(type) {
	case *pb.NeighbourhoodResponse:
		sortEdges(golden, loose)
		if answer, same := got.(*pb.NeighbourhoodResponse); same {
			sortEdges(answer, loose)
		}
	case *pb.ChangesResponse:
		answer, same := got.(*pb.ChangesResponse)
		if !same {
			return ""
		}
		problem := backwards(answer)
		settle(golden.GetNodes(), answer.GetNodes(), (*pb.NodeChange).GetAt, loose)
		settle(golden.GetEdges(), answer.GetEdges(), (*pb.EdgeChange).GetAt, loose)
		settle(golden.GetRuns(), answer.GetRuns(), (*pb.ChangeRun).GetAt, loose)
		return problem
	}
	return ""
}

// backwards says which kinds of change of an answer are not in order of time, by the instants the host gave them.
func backwards(answer *pb.ChangesResponse) string {
	var kinds []string
	if !inOrder(answer.GetNodes(), (*pb.NodeChange).GetAt) {
		kinds = append(kinds, "changes of resources")
	}
	if !inOrder(answer.GetEdges(), (*pb.EdgeChange).GetAt) {
		kinds = append(kinds, "changes of relationships")
	}
	if !inOrder(answer.GetRuns(), (*pb.ChangeRun).GetAt) {
		kinds = append(kinds, "runs")
	}
	if len(kinds) == 0 {
		return ""
	}
	return "the " + strings.Join(kinds, ", ") + " are not in order of time"
}

func inOrder[M any](items []M, instant func(M) *timestamppb.Timestamp) bool {
	return slices.IsSortedFunc(items, func(a, b M) int { return instant(a).AsTime().Compare(instant(b).AsTime()) })
}

// sortEdges orders the edges of a neighbourhood by the resources they join, and then by what they say of the
// relationship.
func sortEdges(answer *pb.NeighbourhoodResponse, loose bool) {
	nodes := answer.GetNodes()
	orderBy(answer.GetEdges(), func(edge *pb.Edge) string {
		rest := &pb.Edge{}
		proto.Merge(rest, edge)
		rest.Source, rest.Target = 0, 0
		return strings.Join([]string{
			end(nodes, edge.GetSource(), loose), end(nodes, edge.GetTarget(), loose), reading(rest, loose),
		}, "\x00")
	})
}

// end reads the resource at a position of the nodes of an answer. A position outside them is a reading of its own, so
// that an edge that points nowhere is not taken for one that points somewhere.
func end(nodes []*pb.Node, position int64, loose bool) string {
	if position < 0 || position >= int64(len(nodes)) {
		return "#" + strconv.FormatInt(position, 10)
	}
	return reading(nodes[position].GetResource(), loose)
}

// settle orders each stretch of got that want holds at one instant. The stretches are those of want, by position: an
// answer with other entries than the golden one is not made equal to it by an order.
func settle[M proto.Message](want, got []M, instant func(M) *timestamppb.Timestamp, loose bool) {
	key := func(item M) string { return reading(item, loose) }
	for start := 0; start < len(want); {
		stop := start + 1
		for stop < len(want) && instant(want[stop]).AsTime().Equal(instant(want[start]).AsTime()) {
			stop++
		}
		orderBy(want[start:stop], key)
		if len(got) == len(want) {
			orderBy(got[start:stop], key)
		}
		start = stop
	}
}

// orderBy sorts items in place by the key of each, which it reads once.
func orderBy[T any](items []T, key func(T) string) {
	keys := make([]string, len(items))
	order := make([]int, len(items))
	for i := range items {
		keys[i], order[i] = key(items[i]), i
	}
	slices.SortStableFunc(order, func(a, b int) int { return strings.Compare(keys[a], keys[b]) })
	sorted := make([]T, len(items))
	for i, from := range order {
		sorted[i] = items[from]
	}
	copy(items, sorted)
}
