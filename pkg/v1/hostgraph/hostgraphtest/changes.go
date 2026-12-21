package hostgraphtest

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
)

// A unit names one exact identity scope or all scopes. A query, in contrast, can select several values
// for a dimension and leave other dimensions unconstrained.
func scopeMatches(wanted, actual []resourcev2.ScopeEntry) bool {
	if len(wanted) == 0 {
		return true
	}
	return len(wanted) == len(actual) && scopeKey(wanted) == scopeKey(actual)
}

func within(query resourcev2.QueryScope, actual []resourcev2.ScopeEntry) bool {
	for _, constraint := range query {
		if constraint.Match == resourcev2.ScopeAny {
			continue
		}
		matched := slices.ContainsFunc(actual, func(entry resourcev2.ScopeEntry) bool {
			return entry.Dimension == constraint.Dimension && constraint.Values != nil &&
				slices.Contains(*constraint.Values, entry.Value)
		})
		if !matched {
			return false
		}
	}
	return true
}

type scope func(Ref) bool

type changeScope struct {
	selects       scope
	depths        map[string]int
	relationships []string
}

func (h *Host) connectionsScope(connections []hostgraph.WatchConnection) (changeScope, error) {
	for _, named := range connections {
		if err := h.connection(named.PluginID, named.Connection); err != nil {
			return changeScope{}, err
		}
	}
	return changeScope{selects: func(ref Ref) bool {
		if !h.recorded(ref) {
			return false
		}
		return len(connections) == 0 || slices.ContainsFunc(connections, func(named hostgraph.WatchConnection) bool {
			return named.Connection == ref.Connection && (len(named.Types) == 0 || slices.Contains(named.Types, ref.Type)) &&
				within(named.Scope, ref.Scope)
		})
	}}, nil
}

func abs(n int) int { return max(n, -n) }

// unionScope selects what either walk reaches, each resource at the shorter of the distances the two walks give it.
func unionScope(earlier, later walkResult, relationships []string) changeScope {
	depths := maps.Clone(earlier.depth)
	for key, depth := range later.depth {
		if held, seen := depths[key]; !seen || abs(depth) < abs(held) {
			depths[key] = depth
		}
	}
	return changeScope{
		depths: depths, relationships: relationships,
		selects: func(ref Ref) bool { _, within := depths[ref.key()]; return within },
	}
}

func (h *Host) around(root Ref, from, to time.Time, up, down int, relationships []string) changeScope {
	if from.IsZero() && len(h.log) != 0 {
		from = h.log[0].at
	}
	earlier := h.walk(root, from, up, down, relationships, hostgraph.MaxNeighbourhoodNodes)
	later := h.walk(root, to, up, down, relationships, hostgraph.MaxNeighbourhoodNodes)
	return unionScope(earlier, later, relationships)
}

// edgeDepth is the depth of the nearer end of an edge, with the sign of that end. A population read has no depths,
// and an edge of it has depth zero.
func (s changeScope) edgeDepth(held *edge) int {
	from, to := s.depths[held.from.key()], s.depths[held.to.key()]
	if abs(to) < abs(from) || (abs(to) == abs(from) && to < from) {
		return to
	}
	return from
}

// Admit the entry before it can occupy a page or wake a reader. A relationship needs both ends;
// a run needs at least one link, and projection below strips the other links.
func (s changeScope) admits(entry *change, runs bool) bool {
	switch {
	case entry.run != nil:
		return runs && slices.ContainsFunc(entry.run.refs, func(id object) bool { return s.selects(id.ref) })
	case entry.edge != nil:
		return (len(s.relationships) == 0 || slices.Contains(s.relationships, entry.edge.rel)) &&
			s.selects(entry.edge.from) && s.selects(entry.edge.to)
	default:
		return s.selects(entry.node)
	}
}

func (h *Host) project(answer *hostgraph.Changes, entry *change, selected changeScope) {
	switch {
	case entry.run != nil:
		h.addRun(answer, entry.run, selected.selects)
	case entry.edge != nil:
		link := h.edgeChange(entry.edge, entry.kind, entry.at)
		link.Depth = selected.edgeDepth(entry.edge)
		answer.Edges = append(answer.Edges, *link)
	default:
		answer.Nodes = append(answer.Nodes, hostgraph.NodeChange{
			At: entry.at, Kind: entry.kind, Resource: h.resourceAt(entry.node, entry.at),
			Depth: selected.depths[entry.node.key()],
		})
	}
}

func (c *change) order() int {
	const (
		nodeOrder = iota
		edgeOrder
		runOrder
	)
	switch {
	case c.edge != nil:
		return edgeOrder
	case c.run != nil:
		return runOrder
	default:
		return nodeOrder
	}
}

func (h *Host) selection(request *hostgraph.ChangesRequest, to time.Time) (changeScope, error) {
	if request.Target.Reference == nil && request.Target.Handle == "" {
		if request.Target.PluginID != "" || request.Target.Connection != "" {
			return changeScope{}, invalidRequest("A read of populations names its connections in Connections.")
		}
		selected, err := h.connectionsScope(request.Connections)
		if err != nil {
			return changeScope{}, err
		}
		if len(request.Connections) == 0 {
			return selected, h.requireRecording("")
		}
		for _, named := range request.Connections {
			if h.readsAny(named.Connection) {
				return selected, nil
			}
		}
		return changeScope{}, noRecording()
	}
	if len(request.Connections) != 0 {
		return changeScope{}, invalidRequest("A read of one resource names no connections.")
	}
	root, err := h.target(request.Target, to)
	if err != nil {
		return changeScope{}, err
	}
	return h.around(root, request.From, to, request.Up, request.Down, request.Relationships), nil
}

// Changes implements [hostgraph.Service].
func (h *Host) Changes(_ context.Context, request hostgraph.ChangesRequest) (hostgraph.Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pos, err := h.changesPosition(request)
	if err != nil {
		return hostgraph.Changes{}, err
	}
	to := h.at(request.To)
	selected, err := h.selection(&request, to)
	if err != nil {
		return hostgraph.Changes{}, err
	}
	var entries []*change
	for i := range h.log[:pos.horizon] {
		item := &h.log[i]
		if item.at.After(request.From) && !item.at.After(to) && selected.admits(item, request.Runs) {
			entries = append(entries, item)
		}
	}
	slices.SortStableFunc(entries, func(a, b *change) int {
		if byTime := a.at.Compare(b.at); byTime != 0 {
			return byTime
		}
		return cmp.Compare(a.order(), b.order())
	})
	listed, next, err := paged(
		h, pos, entries, request.Limit, hostgraph.MaxChangeEntries, hostgraph.DefaultChangeEntries,
	)
	if err != nil {
		return hostgraph.Changes{}, err
	}
	answer := hostgraph.Changes{Page: h.page(false)}
	answer.Next = next
	for _, item := range listed {
		h.project(&answer, item, selected)
	}
	return answer, nil
}
