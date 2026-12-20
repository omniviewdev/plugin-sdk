package hostgraph

import (
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// The requests, from Go to the wire and back. A request is the plugin's word: the SDK checks it with validate before
// it sends it, and the server checks what it decoded with validate again before the host's service sees it.

func (r InfoRequest) proto() *pb.InfoRequest {
	return &pb.InfoRequest{PluginId: r.PluginID, Connection: r.Connection}
}

func infoRequestFrom(p *pb.InfoRequest) InfoRequest {
	return InfoRequest{PluginID: p.GetPluginId(), Connection: p.GetConnection()}
}

func (r NeighbourhoodRequest) proto() *pb.NeighbourhoodRequest {
	return &pb.NeighbourhoodRequest{
		Target: r.Target.proto(), At: timestamp(r.At), Up: int64(r.Up), Down: int64(r.Down), Relationships: r.Relationships,
		Attributes: r.Attributes, Counts: r.Counts, CountBy: r.CountBy, MaxNodes: int64(r.MaxNodes),
	}
}

func neighbourhoodRequestFrom(p *pb.NeighbourhoodRequest) (NeighbourhoodRequest, error) {
	target, err := targetFrom(p.GetTarget())
	if err != nil {
		return NeighbourhoodRequest{}, err
	}
	at, err := instant(p.GetAt(), "the instant of a read")
	return NeighbourhoodRequest{
		Target:        target,
		At:            at,
		Up:            toInt(p.GetUp()),
		Down:          toInt(p.GetDown()),
		Relationships: nilIfEmpty(p.GetRelationships()),
		Attributes:    nilIfEmpty(p.GetAttributes()),
		Counts:        p.GetCounts(),
		CountBy:       p.GetCountBy(),
		MaxNodes:      toInt(p.GetMaxNodes()),
	}, err
}

func (r HistoryRequest) proto() *pb.HistoryRequest {
	return &pb.HistoryRequest{
		Target: r.Target.proto(), From: timestamp(r.From), To: timestamp(r.To), Attributes: r.Attributes, Count: r.Count,
		Limit: int64(r.Limit), Cursor: r.Cursor,
	}
}

func historyRequestFrom(p *pb.HistoryRequest) (HistoryRequest, error) {
	target, err := targetFrom(p.GetTarget())
	if err != nil {
		return HistoryRequest{}, err
	}
	window, err := instants("the window of a read", p.GetFrom(), p.GetTo())
	return HistoryRequest{
		Target:     target,
		From:       windowAt(window, 0),
		To:         windowAt(window, 1),
		Attributes: nilIfEmpty(p.GetAttributes()),
		Count:      p.GetCount(),
		Limit:      toInt(p.GetLimit()), Cursor: p.GetCursor(),
	}, err
}

// windowAt reads one end of a window that instants returned, and the zero time when it returned none.
func windowAt(window []time.Time, end int) time.Time {
	if end < len(window) {
		return window[end]
	}
	return time.Time{}
}

func (c WatchConnection) proto() (*pb.WatchConnection, error) {
	var scope *resourcepb.QueryScope
	if len(c.Scope) != 0 {
		decoded, err := resourcev2.ToProtoQueryScope(c.Scope)
		if err != nil {
			return nil, wireError("the scope of a connection is not valid")
		}
		scope = decoded
	}
	return &pb.WatchConnection{PluginId: c.PluginID, Connection: c.Connection, Types: c.Types, Scope: scope}, nil
}

func watchConnectionFrom(p *pb.WatchConnection) (WatchConnection, error) {
	var scope resourcev2.QueryScope
	if p.GetScope() != nil {
		decoded, err := resourcev2.FromProtoQueryScope(p.GetScope())
		if err != nil {
			return WatchConnection{}, wireError("the scope of a connection is not valid")
		}
		scope = decoded
	}
	return WatchConnection{
		PluginID:   p.GetPluginId(),
		Connection: p.GetConnection(),
		Types:      nilIfEmpty(p.GetTypes()),
		Scope:      scope,
	}, nil
}

func watchConnectionsProto(connections []WatchConnection) ([]*pb.WatchConnection, error) {
	return eachFrom(connections, WatchConnection.proto)
}

func (r ChangesRequest) proto() (*pb.ChangesRequest, error) {
	connections, err := watchConnectionsProto(r.Connections)
	if err != nil {
		return nil, err
	}
	return &pb.ChangesRequest{
		Target:        r.Target.proto(),
		Up:            int64(r.Up),
		Down:          int64(r.Down),
		Relationships: r.Relationships,
		Connections:   connections,
		From:          timestamp(r.From), To: timestamp(r.To), Runs: r.Runs, Limit: int64(r.Limit), Cursor: r.Cursor,
	}, nil
}

func changesRequestFrom(p *pb.ChangesRequest) (ChangesRequest, error) {
	target, err := targetFrom(p.GetTarget())
	if err != nil {
		return ChangesRequest{}, err
	}
	connections, err := eachFrom(p.GetConnections(), watchConnectionFrom)
	if err != nil {
		return ChangesRequest{}, err
	}
	window, err := instants("the window of a read", p.GetFrom(), p.GetTo())
	return ChangesRequest{
		Target:        target,
		Up:            toInt(p.GetUp()),
		Down:          toInt(p.GetDown()),
		Relationships: nilIfEmpty(p.GetRelationships()),
		Connections:   connections,
		From:          windowAt(window, 0),
		To:            windowAt(window, 1),
		Runs:          p.GetRuns(),
		Limit:         toInt(p.GetLimit()),
		Cursor:        p.GetCursor(),
	}, err
}

func (r DiffRequest) proto() *pb.DiffRequest {
	return &pb.DiffRequest{
		Target:        r.Target.proto(),
		Up:            int64(r.Up),
		Down:          int64(r.Down),
		Relationships: r.Relationships,
		From:          timestamp(r.From),
		To:            timestamp(r.To), Runs: r.Runs,
	}
}

func diffRequestFrom(p *pb.DiffRequest) (DiffRequest, error) {
	target, err := targetFrom(p.GetTarget())
	if err != nil {
		return DiffRequest{}, err
	}
	window, err := instants("the window of a read", p.GetFrom(), p.GetTo())
	return DiffRequest{
		Target: target, Up: toInt(p.GetUp()), Down: toInt(p.GetDown()), Relationships: nilIfEmpty(p.GetRelationships()),
		From: windowAt(window, 0), To: windowAt(window, 1), Runs: p.GetRuns(),
	}, err
}

func (r FindRequest) proto() *pb.FindRequest {
	var key *pb.FindKey
	if r.Key != nil {
		key = &pb.FindKey{Kind: r.Key.Kind, Value: r.Key.Value, Relationship: r.Key.Relationship}
	}
	var count *pb.FindCount
	if r.Count != nil {
		count = &pb.FindCount{Types: r.Count.Types}
	}
	return &pb.FindRequest{
		Target:         r.Target.proto(),
		Type:           r.Type,
		Scope:          scopeEntriesProto(r.Scope),
		Prefix:         r.Prefix,
		At:             timestamp(r.At),
		Limit:          int64(r.Limit),
		Cursor:         r.Cursor,
		IncludeRemoved: r.IncludeRemoved,
		Name:           r.Name,
		Labels:         r.Labels,
		Key:            key,
		Identifier:     r.Identifier,
		Attributes:     r.Attributes,
		Count:          count,
	}
}

func findRequestFrom(p *pb.FindRequest) (FindRequest, error) {
	target, err := targetFrom(p.GetTarget())
	if err != nil {
		return FindRequest{}, err
	}
	at, err := instant(p.GetAt(), "the instant of a read")
	if err != nil {
		return FindRequest{}, err
	}
	request := FindRequest{
		Target: target,
		Type:   p.GetType(),
		Scope:  scopeEntriesFrom(p.GetScope()),
		Prefix: p.GetPrefix(),
		At:     at,
		Limit:  toInt(p.GetLimit()),
		Cursor: p.GetCursor(), IncludeRemoved: p.GetIncludeRemoved(), Name: p.GetName(), Identifier: p.GetIdentifier(),
		Attributes: nilIfEmpty(p.GetAttributes()),
	}
	if len(p.GetLabels()) != 0 {
		request.Labels = p.GetLabels()
	}
	if key := p.GetKey(); key != nil {
		request.Key = &FindKey{Kind: key.GetKind(), Value: key.GetValue(), Relationship: key.GetRelationship()}
	}
	if count := p.GetCount(); count != nil {
		request.Count = &FindCount{Types: count.GetTypes()}
	}
	return request, nil
}

func (r PathRequest) proto() *pb.PathRequest {
	return &pb.PathRequest{
		From: r.From.proto(), To: r.To.proto(), Direction: string(r.Direction), At: timestamp(r.At), Hops: int64(r.Hops),
		Relationships: r.Relationships,
	}
}

func pathRequestFrom(p *pb.PathRequest) (PathRequest, error) {
	from, err := targetFrom(p.GetFrom())
	if err != nil {
		return PathRequest{}, err
	}
	to, err := targetFrom(p.GetTo())
	if err != nil {
		return PathRequest{}, err
	}
	at, err := instant(p.GetAt(), "the instant of a read")
	return PathRequest{
		From: from, To: to, Direction: PathDirection(p.GetDirection()), At: at, Hops: toInt(p.GetHops()),
		Relationships: nilIfEmpty(p.GetRelationships()),
	}, err
}

func (r ExplainRequest) proto() *pb.ExplainRequest {
	return &pb.ExplainRequest{From: r.From.proto(), To: r.To.proto(), At: timestamp(r.At), Hops: int64(r.Hops)}
}

func explainRequestFrom(p *pb.ExplainRequest) (ExplainRequest, error) {
	from, err := targetFrom(p.GetFrom())
	if err != nil {
		return ExplainRequest{}, err
	}
	to, err := targetFrom(p.GetTo())
	if err != nil {
		return ExplainRequest{}, err
	}
	at, err := instant(p.GetAt(), "the instant of a read")
	return ExplainRequest{From: from, To: to, At: at, Hops: toInt(p.GetHops())}, err
}

func (r CoverageRequest) proto() *pb.CoverageRequest {
	return &pb.CoverageRequest{
		Target: r.Target.proto(),
		Units:  each(r.Units, Unit.proto),
		Type:   r.Type,
		From:   timestamp(r.From),
		To:     timestamp(r.To),
	}
}

func coverageRequestFrom(p *pb.CoverageRequest) (CoverageRequest, error) {
	target, err := targetFrom(p.GetTarget())
	if err != nil {
		return CoverageRequest{}, err
	}
	window, err := instants("the window of a read", p.GetFrom(), p.GetTo())
	return CoverageRequest{
		Target: target,
		Units:  each(p.GetUnits(), unitFrom),
		Type:   p.GetType(),
		From:   windowAt(window, 0),
		To:     windowAt(window, 1),
	}, err
}

func (r CatalogRequest) proto() *pb.CatalogRequest {
	return &pb.CatalogRequest{Target: r.Target.proto()}
}

func catalogRequestFrom(p *pb.CatalogRequest) (CatalogRequest, error) {
	target, err := targetFrom(p.GetTarget())
	return CatalogRequest{Target: target}, err
}

func (r ActionRunsRequest) proto() *pb.ActionRunsRequest {
	return &pb.ActionRunsRequest{
		Target: r.Target.proto(),
		Units:  each(r.Units, Unit.proto),
		From:   timestamp(r.From),
		To:     timestamp(r.To),
		Limit:  int64(r.Limit),
		Cursor: r.Cursor,
	}
}

func actionRunsRequestFrom(p *pb.ActionRunsRequest) (ActionRunsRequest, error) {
	target, err := targetFrom(p.GetTarget())
	if err != nil {
		return ActionRunsRequest{}, err
	}
	window, err := instants("the window of a read", p.GetFrom(), p.GetTo())
	return ActionRunsRequest{
		Target: target, Units: each(p.GetUnits(), unitFrom), From: windowAt(window, 0), To: windowAt(window, 1),
		Limit: toInt(p.GetLimit()), Cursor: p.GetCursor(),
	}, err
}

func (r WatchRequest) proto() (*pb.WatchRequest, error) {
	connections, err := watchConnectionsProto(r.Connections)
	if err != nil {
		return nil, err
	}
	var root *pb.WatchRoot
	if r.Root != nil {
		root = &pb.WatchRoot{
			Target: r.Root.Target.proto(), Up: int64(r.Root.Up), Down: int64(r.Root.Down), Relationships: r.Root.Relationships,
		}
	}
	return &pb.WatchRequest{Connections: connections, Root: root, Cursor: r.Cursor}, nil
}

func watchRequestFrom(p *pb.WatchRequest) (WatchRequest, error) {
	connections, err := eachFrom(p.GetConnections(), watchConnectionFrom)
	if err != nil {
		return WatchRequest{}, err
	}
	request := WatchRequest{Connections: connections, Cursor: p.GetCursor()}
	if root := p.GetRoot(); root != nil {
		target, targetErr := targetFrom(root.GetTarget())
		if targetErr != nil {
			return WatchRequest{}, targetErr
		}
		request.Root = &WatchRoot{
			Target:        target,
			Up:            toInt(root.GetUp()),
			Down:          toInt(root.GetDown()),
			Relationships: nilIfEmpty(root.GetRelationships()),
		}
	}
	return request, nil
}
