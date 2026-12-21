package hostgraph

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// errWire is wrapped by every error of a message that carries a value the SDK does not accept: an unknown word, an
// instant out of range, an edge that names no node. The server maps it to INVALID_REQUEST and the client to INTERNAL,
// because a request is the plugin's fault and an answer is the host's.
var errWire = errors.New("hostgraph: value not accepted")

func wireError(what string) error { return fmt.Errorf("%w: %s", errWire, what) }

// each maps a list, and answers nil for an empty one so that an empty list and a missing list are one thing.
func each[A, B any](in []A, convert func(A) B) []B {
	if len(in) == 0 {
		return nil
	}
	out := make([]B, len(in))
	for i := range in {
		out[i] = convert(in[i])
	}
	return out
}

func eachFrom[A, B any](in []A, convert func(A) (B, error)) ([]B, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]B, len(in))
	for i := range in {
		value, err := convert(in[i])
		if err != nil {
			return nil, err
		}
		out[i] = value
	}
	return out, nil
}

func timestamp(at time.Time) *timestamppb.Timestamp {
	if at.IsZero() {
		return nil
	}
	return timestamppb.New(at)
}

func representable(at time.Time) bool {
	return at.UnixMicro() > 0 && timestamppb.New(at).IsValid()
}

func instant(at *timestamppb.Timestamp, what string) (time.Time, error) {
	if at == nil {
		return time.Time{}, nil
	}
	value := at.AsTime()
	if !at.IsValid() || value.UnixMicro() <= 0 {
		return time.Time{}, wireError(what + " is not an instant")
	}
	return value, nil
}

// Both ends are optional. Compare the values the history actually receives, not the nanoseconds on the wire.
func checkWindow(from, to time.Time) error {
	if !from.IsZero() && !to.IsZero() && from.UnixMicro() >= to.UnixMicro() {
		return wireError("a window must start before it ends")
	}
	return nil
}

func windowFrom(from, to *timestamppb.Timestamp) (time.Time, time.Time, error) {
	start, err := instant(from, "the start of a window")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end, err := instant(to, "the end of a window")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return start, end, checkWindow(start, end)
}

// instants reads the instants of a message in order, and names the first that is not valid.
func instants(what string, in ...*timestamppb.Timestamp) ([]time.Time, error) {
	out := make([]time.Time, len(in))
	for i, at := range in {
		value, err := instant(at, what)
		if err != nil {
			return nil, err
		}
		out[i] = value
	}
	return out, nil
}

// toInt reads a number of the wire. A number past what an int holds is clamped: a bound of the SDK is far below it.
func toInt(n int64) int {
	return int(min(max(n, math.MinInt), math.MaxInt))
}

func rawJSON(text, what string) (json.RawMessage, error) {
	if text == "" {
		return nil, nil
	}
	data := json.RawMessage(text)
	if !json.Valid(data) {
		return nil, wireError(what + " is not JSON")
	}
	return data, nil
}

// A closed set of words.
type closedWord interface {
	~string
	valid() bool
}

func closed[T closedWord](value, what string, mayBeEmpty bool) (T, error) {
	word := T(value)
	if value == "" && mayBeEmpty {
		return word, nil
	}
	if !word.valid() {
		return "", wireError("unknown " + what)
	}
	return word, nil
}

func closedList[T closedWord](values []string, what string) ([]T, error) {
	return eachFrom(values, func(value string) (T, error) { return closed[T](value, what, false) })
}

func words[T ~string](list []T) []string {
	return each(list, func(word T) string { return string(word) })
}

func referenceProto(reference *resourcev2.ResourceReference) *resourcepb.ResourceReference {
	if reference == nil {
		return nil
	}
	address := &reference.Address
	return &resourcepb.ResourceReference{
		Address: &resourcepb.ResourceAddress{
			Provider:  address.Provider,
			Authority: address.Authority,
			Type:      address.Type,
			Scope:     scopeEntriesProto(address.Scope),
			Id:        address.ID,
		},
		Incarnation: reference.Incarnation,
	}
}

func referenceFrom(reference *resourcepb.ResourceReference) (*resourcev2.ResourceReference, error) {
	if reference == nil {
		return nil, nil //nolint:nilnil // No reference is a value: the target names no resource.
	}
	decoded, err := resourcev2.FromProtoResourceReference(reference)
	if err != nil {
		return nil, wireError("a reference is not valid")
	}
	return &decoded, nil
}

func scopeEntriesProto(scope []resourcev2.ScopeEntry) []*resourcepb.ScopeEntry {
	return each(scope, func(entry resourcev2.ScopeEntry) *resourcepb.ScopeEntry {
		return &resourcepb.ScopeEntry{Dimension: entry.Dimension, Value: entry.Value}
	})
}

func scopeEntriesFrom(scope []*resourcepb.ScopeEntry) []resourcev2.ScopeEntry {
	return each(scope, func(entry *resourcepb.ScopeEntry) resourcev2.ScopeEntry {
		return resourcev2.ScopeEntry{Dimension: entry.GetDimension(), Value: entry.GetValue()}
	})
}

// proto writes a target, and writes none for an empty one: a read of populations names no resource.
func (t Target) proto() *pb.Target {
	if t == (Target{}) {
		return nil
	}
	return &pb.Target{
		PluginId: t.PluginID, Connection: t.Connection, Reference: referenceProto(t.Reference), Handle: string(t.Handle),
	}
}

func targetFrom(p *pb.Target) (Target, error) {
	reference, err := referenceFrom(p.GetReference())
	if err != nil {
		return Target{}, err
	}
	return Target{
		PluginID:   p.GetPluginId(),
		Connection: p.GetConnection(),
		Reference:  reference,
		Handle:     Handle(p.GetHandle()),
	}, nil
}

func (r Resource) proto() *pb.Resource {
	return &pb.Resource{
		PluginId: r.PluginID, Connection: r.Connection, Reference: referenceProto(r.Reference), AddressKey: r.AddressKey,
		Handle: string(r.Handle),
	}
}

func resourceFrom(p *pb.Resource) (Resource, error) {
	reference, err := referenceFrom(p.GetReference())
	if err != nil {
		return Resource{}, err
	}
	return Resource{
		PluginID: p.GetPluginId(), Connection: p.GetConnection(), Reference: reference, AddressKey: p.GetAddressKey(),
		Handle: Handle(p.GetHandle()),
	}, nil
}

func (p Population) proto() *pb.Population {
	return &pb.Population{Connection: p.Connection, Type: p.Type, Scope: p.Scope}
}

func populationFrom(p *pb.Population) Population {
	return Population{Connection: p.GetConnection(), Type: p.GetType(), Scope: p.GetScope()}
}

func (s Skipped) proto() *pb.Skipped {
	return &pb.Skipped{Plugin: s.Plugin, Connection: s.Connection, Reason: string(s.Reason)}
}

func skippedFrom(p *pb.Skipped) (Skipped, error) {
	reason, err := closed[SkipReason](p.GetReason(), "reason of a skipped connection", false)
	return Skipped{Plugin: p.GetPlugin(), Connection: p.GetConnection(), Reason: reason}, err
}

func (u Unread) proto() *pb.Unread {
	return &pb.Unread{Connection: u.Connection, Type: u.Type, Reason: string(u.Reason)}
}

func unreadFrom(p *pb.Unread) (Unread, error) {
	reason, err := closed[UnreadReason](p.GetReason(), "reason of an unread type", false)
	return Unread{Connection: p.GetConnection(), Type: p.GetType(), Reason: reason}, err
}

func (t Truncation) proto() *pb.Truncation {
	return &pb.Truncation{Truncated: t.Truncated, Causes: words(t.Causes)}
}

func truncationFrom(p *pb.Truncation) (Truncation, error) {
	if p == nil {
		return Truncation{}, wireError("missing truncation")
	}
	causes, err := closedList[Cause](p.GetCauses(), "cause of a cut")
	return Truncation{Truncated: p.GetTruncated(), Causes: causes}, err
}

func (c Coverage) proto() *pb.Coverage {
	return &pb.Coverage{
		Partial:            c.Partial,
		Unobserved:         each(c.Unobserved, Population.proto),
		UnobservedTotal:    int64(c.UnobservedTotal),
		HistoryStart:       timestamp(c.HistoryStart),
		BeforeHistoryStart: c.BeforeHistoryStart,
		Skipped:            each(c.Skipped, Skipped.proto),
		Unread:             each(c.Unread, Unread.proto),
	}
}

func coverageFrom(p *pb.Coverage) (Coverage, error) {
	if p == nil {
		return Coverage{}, wireError("missing coverage")
	}
	skipped, err := eachFrom(p.GetSkipped(), skippedFrom)
	if err != nil {
		return Coverage{}, err
	}
	unread, err := eachFrom(p.GetUnread(), unreadFrom)
	if err != nil {
		return Coverage{}, err
	}
	start, err := instant(p.GetHistoryStart(), "the start of the history")
	if err != nil {
		return Coverage{}, err
	}
	if p.GetUnobservedTotal() < 0 {
		return Coverage{}, wireError("a count is negative")
	}
	return Coverage{
		Partial:            p.GetPartial(),
		Unobserved:         each(p.GetUnobserved(), populationFrom),
		UnobservedTotal:    toInt(p.GetUnobservedTotal()),
		HistoryStart:       start,
		BeforeHistoryStart: p.GetBeforeHistoryStart(), Skipped: skipped, Unread: unread,
	}, nil
}

func nilIfEmpty[T any](list []T) []T {
	if len(list) == 0 {
		return nil
	}
	return list
}

func (g Page) proto() *pb.Page {
	return &pb.Page{
		Next:       g.Next,
		Coverage:   g.Coverage.proto(),
		Truncation: g.Truncation.proto(),
		Settled:    timestamp(g.Settled),
	}
}

func pageFrom(p *pb.Page) (Page, error) {
	coverage, err := coverageFrom(p.GetCoverage())
	if err != nil {
		return Page{}, err
	}
	truncation, err := truncationFrom(p.GetTruncation())
	if err != nil {
		return Page{}, err
	}
	settled, err := instant(p.GetSettled(), "the settled instant")
	return Page{Next: p.GetNext(), Coverage: coverage, Truncation: truncation, Settled: settled}, err
}

func (c Count) proto() *pb.Count { return &pb.Count{N: int64(c.N), AtLeast: c.AtLeast} }

func countFrom(p *pb.Count) (Count, error) {
	if p == nil {
		return Count{}, wireError("missing count")
	}
	if p.GetN() < 0 {
		return Count{}, wireError("a count is negative")
	}
	return Count{N: toInt(p.GetN()), AtLeast: p.GetAtLeast()}, nil
}

func optionalCountProto(c *Count) *pb.Count {
	if c == nil {
		return nil
	}
	return c.proto()
}

func optionalCountFrom(p *pb.Count) (*Count, error) {
	if p == nil {
		return nil, nil //nolint:nilnil // No count is a value: the answer says there is none.
	}
	count, err := countFrom(p)
	return &count, err
}

func countReason(reason string, count *Count) (CountReason, error) {
	if (count == nil) == (reason == "") {
		return "", wireError("a count requires either a number or a reason")
	}
	return closed[CountReason](reason, "reason of a count", true)
}

func (u Unit) proto() *pb.Unit {
	return &pb.Unit{Type: u.Type, Scope: scopeEntriesProto(u.Scope)}
}

func unitFrom(p *pb.Unit) Unit {
	return Unit{Type: p.GetType(), Scope: scopeEntriesFrom(p.GetScope())}
}

func (n Node) proto() *pb.Node {
	return &pb.Node{
		Resource:   n.Resource.proto(),
		Depth:      int64(n.Depth),
		State:      string(n.State),
		Unresolved: n.Unresolved,
		Attributes: string(n.Attributes),
	}
}

func nodeFrom(p *pb.Node) (Node, error) {
	resource, err := resourceFrom(p.GetResource())
	if err != nil {
		return Node{}, err
	}
	state, err := closed[NodeState](p.GetState(), "state of a node", false)
	if err != nil {
		return Node{}, err
	}
	attributes, err := rawJSON(p.GetAttributes(), "the facts of a node")
	return Node{
		Resource: resource, Depth: toInt(p.GetDepth()), State: state, Unresolved: p.GetUnresolved(), Attributes: attributes,
	}, err
}

func (e Edge) proto() *pb.Edge {
	return &pb.Edge{
		Source: int64(e.Source),
		Target: int64(e.Target),
		Type:   e.Type,
		Label:  e.Label,
		Sense:  string(e.Sense),
		Origin: string(e.Origin),
		From:   timestamp(e.From),
		To:     timestamp(e.To),
	}
}

func edgeFrom(p *pb.Edge) (Edge, error) {
	sense, err := closed[Sense](p.GetSense(), "sense of an edge", false)
	if err != nil {
		return Edge{}, err
	}
	origin, err := closed[Origin](p.GetOrigin(), "origin of an edge", false)
	if err != nil {
		return Edge{}, err
	}
	ends, err := instants("the interval of an edge", p.GetFrom(), p.GetTo())
	if err != nil {
		return Edge{}, err
	}
	return Edge{
		Source: toInt(p.GetSource()),
		Target: toInt(p.GetTarget()),
		Type:   p.GetType(),
		Label:  p.GetLabel(),
		Sense:  sense,
		Origin: origin,
		From:   ends[0],
		To:     ends[1],
	}, nil
}

// graphFrom reads the nodes and the edges of an answer, and holds the edges to the nodes: an edge names two positions.
func graphFrom(nodes []*pb.Node, edges []*pb.Edge) ([]Node, []Edge, error) {
	decodedNodes, err := eachFrom(nodes, nodeFrom)
	if err != nil {
		return nil, nil, err
	}
	decodedEdges, err := eachFrom(edges, edgeFrom)
	if err != nil {
		return nil, nil, err
	}
	for i := range decodedEdges {
		if decodedEdges[i].Source < 0 || decodedEdges[i].Source >= len(decodedNodes) || decodedEdges[i].Target < 0 ||
			decodedEdges[i].Target >= len(decodedNodes) {
			return nil, nil, wireError("an edge names a node the answer lacks")
		}
	}
	return decodedNodes, decodedEdges, nil
}

func (c RelationshipCount) proto() *pb.RelationshipCount {
	return &pb.RelationshipCount{
		Relationship: c.Relationship,
		Sense:        string(c.Sense),
		Direction:    string(c.Direction),
		Type:         c.Type,
		Count:        c.Count.proto(),
	}
}

func relationshipCountFrom(p *pb.RelationshipCount) (RelationshipCount, error) {
	sense, err := closed[Sense](p.GetSense(), "sense of a count", false)
	if err != nil {
		return RelationshipCount{}, err
	}
	direction, err := closed[CountDirection](p.GetDirection(), "direction of a count", false)
	if err != nil {
		return RelationshipCount{}, err
	}
	count, err := countFrom(p.GetCount())
	return RelationshipCount{
		Relationship: p.GetRelationship(),
		Sense:        sense,
		Direction:    direction,
		Type:         p.GetType(),
		Count:        count,
	}, err
}

func (c AttributeCount) proto() *pb.AttributeCount {
	return &pb.AttributeCount{Value: string(c.Value), Count: c.Count.proto()}
}

func attributeCountFrom(p *pb.AttributeCount) (AttributeCount, error) {
	value, err := rawJSON(p.GetValue(), "the value of a count")
	if err != nil {
		return AttributeCount{}, err
	}
	count, err := countFrom(p.GetCount())
	return AttributeCount{Value: value, Count: count}, err
}

func (c *Counts) proto() *pb.Counts {
	if c == nil {
		return nil
	}
	return &pb.Counts{
		Total: optionalCountProto(c.Total), ByRelationship: each(c.ByRelationship, RelationshipCount.proto),
		ByAttribute: each(c.ByAttribute, AttributeCount.proto), Reason: string(c.Reason),
	}
}

func countsFrom(p *pb.Counts) (*Counts, error) {
	if p == nil {
		return nil, nil //nolint:nilnil // No counts is a value: the request asked for none.
	}
	total, err := optionalCountFrom(p.GetTotal())
	if err != nil {
		return nil, err
	}
	if total == nil && (len(p.GetByRelationship()) != 0 || len(p.GetByAttribute()) != 0) {
		return nil, wireError("groups without a total")
	}
	byRelationship, err := eachFrom(p.GetByRelationship(), relationshipCountFrom)
	if err != nil {
		return nil, err
	}
	byAttribute, err := eachFrom(p.GetByAttribute(), attributeCountFrom)
	if err != nil {
		return nil, err
	}
	reason, err := countReason(p.GetReason(), total)
	return &Counts{Total: total, ByRelationship: byRelationship, ByAttribute: byAttribute, Reason: reason}, err
}
