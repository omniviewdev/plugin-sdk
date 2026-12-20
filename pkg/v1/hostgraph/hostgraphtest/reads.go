package hostgraphtest

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
)

// Info implements [hostgraph.Service].
func (h *Host) Info(_ context.Context, request hostgraph.InfoRequest) (hostgraph.Info, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	info := hostgraph.Info{Available: true, Version: "hostgraphtest", Promptness: "live"}
	if request.Connection == "" {
		return info, nil
	}
	if err := h.connection(request.PluginID, request.Connection); err != nil {
		return hostgraph.Info{}, err
	}
	for _, held := range h.records {
		if held.ref.Connection == request.Connection && len(held.versions) != 0 {
			if first := held.versions[0].from; info.HistoryStart.IsZero() || first.Before(info.HistoryStart) {
				info.HistoryStart = first
			}
		}
	}
	return info, nil
}

// facts projects the recorded facts of a version: the names asked for, or every fact when none is named.
func facts(live *version, names []string) json.RawMessage {
	if live == nil {
		return nil
	}
	projected := make(map[string]json.RawMessage)
	for name, value := range live.facts {
		if len(names) == 0 || slices.Contains(names, name) {
			projected[name] = value
		}
	}
	data, err := json.Marshal(projected)
	if err != nil {
		return nil
	}
	return data
}

type walkResult struct {
	refs   []Ref
	depth  map[string]int
	edges  []*edge
	causes []hostgraph.Cause
}

func (w *walkResult) position(ref Ref) int {
	return slices.IndexFunc(w.refs, func(r Ref) bool { return r.key() == ref.key() })
}

// liveEdges are the edges that hold at an instant and cross a relationship the read follows.
func (h *Host) liveEdges(at time.Time, relationships []string) []*edge {
	var out []*edge
	for _, held := range h.edges {
		if held.start.After(at) || (!held.end.IsZero() && !held.end.After(at)) {
			continue
		}
		if len(relationships) == 0 || slices.Contains(relationships, held.rel) {
			out = append(out, held)
		}
	}
	return out
}

func (h *Host) exists(ref Ref, at time.Time) bool {
	held := h.records[ref.key()]
	return held != nil && h.liveVersion(held, at) != nil
}

// Roles and dispositions of the resources an action run touched.
const (
	roleTarget          = "target"
	roleAffected        = "affected"
	dispositionAccepted = "accepted"
)

// sweeper walks the edges away from a root, in one direction: down follows an edge from the resource it reads from,
// up the other way.
type sweeper struct {
	host   *Host
	result *walkResult
	edges  []*edge
	at     time.Time
	sign   int
	limit  int
}

// step reads the resources one edge away from a resource that the walk has not met, at the depth of the level.
func (s *sweeper) step(current Ref, level int) []Ref {
	var next []Ref
	for _, held := range s.edges {
		far, near := held.to, held.from
		if s.sign < 0 {
			far, near = held.from, held.to
		}
		if near.key() != current.key() || !s.host.exists(far, s.at) {
			continue
		}
		if _, seen := s.result.depth[far.key()]; seen {
			continue
		}
		if len(s.result.refs) >= s.limit {
			s.result.causes = appendOnce(s.result.causes, hostgraph.CauseNodes)
			continue
		}
		s.result.depth[far.key()] = s.sign * level
		s.result.refs = append(s.result.refs, far)
		next = append(next, far)
	}
	return next
}

func (s *sweeper) run(root Ref, levels int) {
	frontier := []Ref{root}
	for level := 1; level <= levels; level++ {
		var next []Ref
		for _, current := range frontier {
			next = append(next, s.step(current, level)...)
		}
		frontier = next
	}
}

// walk reads the neighbourhood of a resource: down follows an edge from the resource it reads from, up the other way.
func (h *Host) walk(root Ref, at time.Time, up, down int, relationships []string, limit int) walkResult {
	result := walkResult{refs: []Ref{root}, depth: map[string]int{root.key(): 0}}
	edges := h.liveEdges(at, relationships)
	(&sweeper{host: h, result: &result, edges: edges, at: at, sign: 1, limit: limit}).run(root, down)
	(&sweeper{host: h, result: &result, edges: edges, at: at, sign: -1, limit: limit}).run(root, up)
	for _, held := range edges {
		_, from := result.depth[held.from.key()]
		_, to := result.depth[held.to.key()]
		if from && to {
			result.edges = append(result.edges, held)
		}
	}
	return result
}

func appendOnce(list []hostgraph.Cause, cause hostgraph.Cause) []hostgraph.Cause {
	if slices.Contains(list, cause) {
		return list
	}
	return append(list, cause)
}

func (h *Host) nodes(walked walkResult, at time.Time, names []string) []hostgraph.Node {
	out := make([]hostgraph.Node, len(walked.refs))
	for i, ref := range walked.refs {
		live := h.liveVersion(h.records[ref.key()], at)
		node := hostgraph.Node{
			Resource: h.resourceOf(ref),
			Depth:    walked.depth[ref.key()],
			State:    hostgraph.NodeLive,
		}
		if len(names) != 0 {
			node.Attributes = facts(live, names)
		}
		out[i] = node
	}
	return out
}

func (h *Host) edgesOf(walked walkResult) []hostgraph.Edge {
	out := make([]hostgraph.Edge, 0, len(walked.edges))
	for _, held := range walked.edges {
		out = append(out, hostgraph.Edge{
			Source: walked.position(held.from), Target: walked.position(held.to), Type: held.rel, Label: held.label,
			Sense:      hostgraph.SenseForward,
			Origin:     hostgraph.OriginStored,
			Attributes: held.attributes,
			From:       held.start,
			To:         held.end,
		})
	}
	return out
}

func (h *Host) walkTruncation(walked walkResult) hostgraph.Page {
	return h.page(len(walked.causes) != 0, walked.causes...)
}

// Neighbourhood implements [hostgraph.Service].
func (h *Host) Neighbourhood(
	_ context.Context,
	request hostgraph.NeighbourhoodRequest,
) (hostgraph.Neighbourhood, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	root, err := h.target(request.Target)
	if err != nil {
		return hostgraph.Neighbourhood{}, err
	}
	if request.CountBy != "" {
		return hostgraph.Neighbourhood{}, unsupported("a count by a fact")
	}
	at := h.at(request.At)
	if !h.exists(root, at) {
		return hostgraph.Neighbourhood{}, notFound()
	}
	limit := request.MaxNodes
	if limit == 0 {
		limit = hostgraph.MaxNeighbourhoodNodes
	}
	walked := h.walk(root, at, request.Up, request.Down, request.Relationships, limit)
	answer := hostgraph.Neighbourhood{
		Page: h.walkTruncation(walked), Nodes: h.nodes(walked, at, request.Attributes), Edges: h.edgesOf(walked),
	}
	if request.Counts {
		answer.Counts = h.firstHop(root, at, request.Relationships)
	}
	return answer, nil
}

// firstHop counts the resources one relationship away from a resource: each is counted once.
func (h *Host) firstHop(root Ref, at time.Time, relationships []string) *hostgraph.Counts {
	seen := map[string]struct{}{}
	counts := map[hostgraph.RelationshipCount]int{}
	var order []hostgraph.RelationshipCount
	for _, held := range h.liveEdges(at, relationships) {
		far, direction := held.to, hostgraph.CountDown
		if held.to.key() == root.key() {
			far, direction = held.from, hostgraph.CountUp
		} else if held.from.key() != root.key() {
			continue
		}
		seen[far.key()] = struct{}{}
		key := hostgraph.RelationshipCount{
			Relationship: held.rel,
			Sense:        hostgraph.SenseForward,
			Direction:    direction,
			Type:         far.Type,
		}
		if counts[key] == 0 {
			order = append(order, key)
		}
		counts[key]++
	}
	total := hostgraph.Count{N: len(seen)}
	out := &hostgraph.Counts{Total: &total}
	for _, key := range order {
		key.Count = hostgraph.Count{N: counts[key]}
		out.ByRelationship = append(out.ByRelationship, key)
	}
	return out
}

// History implements [hostgraph.Service].
func (h *Host) History(_ context.Context, request hostgraph.HistoryRequest) (hostgraph.HistoryResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ref, err := h.target(request.Target)
	if err != nil {
		return hostgraph.HistoryResult{}, err
	}
	held := h.records[ref.key()]
	if held == nil {
		return hostgraph.HistoryResult{}, notFound()
	}
	var versions []hostgraph.ResourceVersion
	for i := len(held.versions) - 1; i >= 0; i-- {
		recorded := &held.versions[i]
		if (!request.To.IsZero() && !recorded.from.Before(request.To)) ||
			(!request.From.IsZero() && !recorded.to.IsZero() && !recorded.to.After(request.From)) {
			continue
		}
		versions = append(versions, hostgraph.ResourceVersion{
			From: recorded.from, To: recorded.to, Incarnation: recorded.incarnation, Labels: recorded.labels,
			Attributes: facts(recorded, request.Attributes), EndReason: recorded.end,
		})
	}
	if request.Count {
		return hostgraph.HistoryResult{Page: h.page(false), Count: &hostgraph.Count{N: len(versions)}}, nil
	}
	list, next, err := paged(
		versions,
		request.Limit,
		hostgraph.MaxHistoryVersions,
		hostgraph.DefaultHistoryVersions,
		request.Cursor,
	)
	if err != nil {
		return hostgraph.HistoryResult{}, err
	}
	page := h.page(false)
	page.Next = next
	return hostgraph.HistoryResult{Page: page, Versions: list}, nil
}

// entry is one item of a read of changes, in the order the page reads them.
type entry struct {
	at   time.Time
	node *hostgraph.NodeChange
	edge *hostgraph.EdgeChange
	refs []Ref
}

// scope says whether a read of populations, or of a neighbourhood, selects a resource.
type scope func(Ref) bool

func connectionScope(connections []hostgraph.WatchConnection) scope {
	return func(ref Ref) bool {
		if len(connections) == 0 {
			return true
		}
		return slices.ContainsFunc(connections, func(selected hostgraph.WatchConnection) bool {
			return selected.Connection == ref.Connection &&
				(len(selected.Types) == 0 || slices.Contains(selected.Types, ref.Type))
		})
	}
}

func (h *Host) entries(from, to time.Time, selects scope, depths map[string]int) []entry {
	var out []entry
	for i := range h.log {
		logged := &h.log[i]
		if !logged.at.After(from) || logged.at.After(to) || !slices.ContainsFunc(logged.refs, selects) {
			continue
		}
		item := entry{at: logged.at, refs: logged.refs}
		if logged.node != nil {
			node := *logged.node
			node.Depth = depths[logged.refs[0].key()]
			item.node = &node
		} else {
			link := *logged.edge
			link.Depth = min(depths[logged.refs[0].key()], depths[logged.refs[1].key()])
			item.edge = &link
		}
		out = append(out, item)
	}
	slices.SortStableFunc(out, func(a, b entry) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		if (a.node != nil) != (b.node != nil) {
			if a.node != nil {
				return -1
			}
			return 1
		}
		return 0
	})
	return out
}

func (h *Host) runsIn(from, to time.Time, selects scope, runs bool) []hostgraph.ChangeRun {
	if !runs {
		return nil
	}
	var out []hostgraph.ChangeRun
	for i := range h.runs {
		run := h.runs[i]
		refs := h.runRefs[run.RunID]
		if run.Finished.After(from) && !run.Finished.After(to) && slices.ContainsFunc(refs, selects) {
			out = append(out, hostgraph.ChangeRun{RunChange: h.runChange(run, refs), At: run.Finished})
		}
	}
	return out
}

func (h *Host) runChange(run hostgraph.ActionRun, refs []Ref) hostgraph.RunChange {
	change := hostgraph.RunChange{
		RunID:     run.RunID,
		ActionID:  run.ActionID,
		ActorKind: run.ActorKind,
		Started:   run.Started,
		Finished:  run.Finished,
		Outcome:   run.Outcome,
	}
	for i, ref := range refs {
		link := hostgraph.RunLink{Resource: h.resourceOf(ref), Role: roleTarget}
		if i != 0 {
			link.Role, link.Disposition = roleAffected, dispositionAccepted
		}
		change.Links = append(change.Links, link)
	}
	return change
}

// Changes implements [hostgraph.Service].
func (h *Host) Changes(_ context.Context, request hostgraph.ChangesRequest) (hostgraph.Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	to := h.at(request.To)
	selects, depths, err := h.changeScope(
		request.Target,
		request.Up,
		request.Down,
		request.Relationships,
		request.Connections,
		request.From,
		to,
	)
	if err != nil {
		return hostgraph.Changes{}, err
	}
	return h.changes(selects, depths, request.From, to, request.Runs, request.Limit, request.Cursor)
}

func (h *Host) changeScope(
	target hostgraph.Target,
	up, down int,
	relationships []string,
	connections []hostgraph.WatchConnection,
	from, to time.Time,
) (scope, map[string]int, error) {
	if target.Reference == nil && target.Handle == "" {
		for _, named := range connections {
			if err := h.connection(named.PluginID, named.Connection); err != nil {
				return nil, nil, err
			}
		}
		return connectionScope(connections), nil, nil
	}
	root, err := h.target(target)
	if err != nil {
		return nil, nil, err
	}
	depths := map[string]int{}
	for _, at := range []time.Time{from, to} {
		for key, depth := range h.walk(root, at, up, down, relationships, hostgraph.MaxNeighbourhoodNodes).depth {
			if held, seen := depths[key]; !seen || abs(depth) < abs(held) {
				depths[key] = depth
			}
		}
	}
	return func(ref Ref) bool { _, within := depths[ref.key()]; return within }, depths, nil
}

func abs(n int) int { return max(n, -n) }

func (h *Host) changes(
	selects scope,
	depths map[string]int,
	from, to time.Time,
	runs bool,
	limit int,
	cursor string,
) (hostgraph.Changes, error) {
	items := h.entries(from, to, selects, depths)
	listed, next, err := paged(items, limit, hostgraph.MaxChangeEntries, hostgraph.DefaultChangeEntries, cursor)
	if err != nil {
		return hostgraph.Changes{}, err
	}
	answer := hostgraph.Changes{Page: h.page(false)}
	answer.Next = next
	for _, item := range listed {
		if item.node != nil {
			answer.Nodes = append(answer.Nodes, *item.node)
		} else {
			answer.Edges = append(answer.Edges, *item.edge)
		}
	}
	answer.Runs = h.runsIn(from, to, selects, runs)
	return answer, nil
}

// Diff implements [hostgraph.Service].
func (h *Host) Diff(_ context.Context, request hostgraph.DiffRequest) (hostgraph.Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	root, err := h.target(request.Target)
	if err != nil {
		return hostgraph.Changes{}, err
	}
	to := h.at(request.To)
	earlier := h.walk(
		root,
		request.From,
		request.Up,
		request.Down,
		request.Relationships,
		hostgraph.MaxNeighbourhoodNodes,
	)
	later := h.walk(root, to, request.Up, request.Down, request.Relationships, hostgraph.MaxNeighbourhoodNodes)
	answer := hostgraph.Changes{Page: h.page(false)}
	for _, ref := range union(earlier.refs, later.refs) {
		before, after := h.liveVersion(h.records[ref.key()], request.From), h.liveVersion(h.records[ref.key()], to)
		kind := hostgraph.ChangeKind("")
		switch {
		case before == nil && after != nil:
			kind = hostgraph.ChangeAdded
		case before != nil && after == nil:
			kind = hostgraph.ChangeRemoved
		case before != nil && after != nil && !sameVersion(before, after):
			kind = hostgraph.ChangeModified
		}
		if kind != "" {
			answer.Nodes = append(
				answer.Nodes,
				hostgraph.NodeChange{
					Kind:     kind,
					At:       to,
					Resource: h.resourceOf(ref),
					Depth:    later.depth[ref.key()],
				},
			)
		}
	}
	answer.Edges = h.diffEdges(earlier, later, to)
	selects := func(ref Ref) bool {
		return slices.ContainsFunc(union(earlier.refs, later.refs), func(r Ref) bool { return r.key() == ref.key() })
	}
	answer.Runs = h.runsIn(request.From, to, selects, request.Runs)
	return answer, nil
}

func union(a, b []Ref) []Ref {
	out := slices.Clone(a)
	for _, ref := range b {
		if !slices.ContainsFunc(out, func(r Ref) bool { return r.key() == ref.key() }) {
			out = append(out, ref)
		}
	}
	return out
}

func (h *Host) diffEdges(earlier, later walkResult, to time.Time) []hostgraph.EdgeChange {
	var out []hostgraph.EdgeChange
	for _, held := range later.edges {
		if !slices.Contains(earlier.edges, held) {
			out = append(out, *h.edgeChange(held, hostgraph.ChangeAdded, to))
		}
	}
	for _, held := range earlier.edges {
		if !slices.Contains(later.edges, held) {
			out = append(out, *h.edgeChange(held, hostgraph.ChangeRemoved, to))
		}
	}
	return out
}

// Find implements [hostgraph.Service].
func (h *Host) Find(_ context.Context, request hostgraph.FindRequest) (hostgraph.Matches, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.connection(request.Target.PluginID, request.Target.Connection); err != nil {
		return hostgraph.Matches{}, err
	}
	if request.Key != nil || request.Identifier != "" {
		return hostgraph.Matches{}, unsupported("keys")
	}
	at := h.at(request.At)
	if request.Count != nil {
		return h.countTypes(request, at), nil
	}
	var found []hostgraph.Match
	for _, held := range h.sorted(request.Target.Connection) {
		if match, ok := h.matches(held, &request, at); ok {
			found = append(found, match)
		}
	}
	list, next, err := paged(
		found,
		request.Limit,
		hostgraph.MaxFindResults,
		hostgraph.DefaultFindResults,
		request.Cursor,
	)
	if err != nil {
		return hostgraph.Matches{}, err
	}
	page := h.page(false)
	page.Next = next
	return hostgraph.Matches{Page: page, Matches: list}, nil
}

// sorted lists the records of a connection in order of type, scope and name.
func (h *Host) sorted(connection string) []*record {
	var out []*record
	for _, held := range h.records {
		if held.ref.Connection == connection {
			out = append(out, held)
		}
	}
	slices.SortFunc(out, func(a, b *record) int { return strings.Compare(a.ref.key(), b.ref.key()) })
	return out
}

func (h *Host) matches(held *record, request *hostgraph.FindRequest, at time.Time) (hostgraph.Match, bool) {
	ref := held.ref
	if (request.Type != "" && ref.Type != request.Type) || !strings.HasPrefix(ref.Name, request.Prefix) ||
		(request.Name != "" && ref.Name != request.Name) {
		return hostgraph.Match{}, false
	}
	for _, wanted := range request.Scope {
		if !slices.Contains(ref.Scope, wanted) {
			return hostgraph.Match{}, false
		}
	}
	live := h.liveVersion(held, at)
	if live == nil && !request.IncludeRemoved {
		return hostgraph.Match{}, false
	}
	shown := live
	if shown == nil {
		shown = &held.versions[len(held.versions)-1]
	}
	for label, value := range request.Labels {
		if shown.labels[label] != value {
			return hostgraph.Match{}, false
		}
	}
	match := hostgraph.Match{Resource: h.resourceOf(ref), State: hostgraph.NodeLive}
	if len(request.Attributes) != 0 {
		match.Attributes = facts(shown, request.Attributes)
	}
	if live == nil {
		match.Removed, match.RemovedAt, match.State = true, shown.to, hostgraph.NodeRemoved
	}
	return match, true
}

func (h *Host) countTypes(request hostgraph.FindRequest, at time.Time) hostgraph.Matches {
	answer := hostgraph.Matches{Page: h.page(false)}
	for _, typeName := range request.Count.Types {
		n := 0
		for _, held := range h.sorted(request.Target.Connection) {
			if held.ref.Type == typeName && h.liveVersion(held, at) != nil {
				n++
			}
		}
		answer.Counts = append(answer.Counts, hostgraph.CountRow{
			Plugin: h.plugin, Connection: request.Target.Connection, Type: typeName, Count: &hostgraph.Count{N: n},
		})
	}
	return answer
}

// step is a resource a search for a chain has reached, the edge it came by and the step before it.
type step struct {
	ref  Ref
	via  *edge
	prev int
}

// unwind reads the chain that ends at a step of a search, first resource first.
func unwind(steps []step, last int) ([]Ref, []*edge) {
	var refs []Ref
	var via []*edge
	for at := last; at >= 0; at = steps[at].prev {
		refs = append([]Ref{steps[at].ref}, refs...)
		if steps[at].via != nil {
			via = append([]*edge{steps[at].via}, via...)
		}
	}
	return refs, via
}

func depthOf(steps []step, at int) int {
	depth := 0
	for ; steps[at].prev >= 0; at = steps[at].prev {
		depth++
	}
	return depth
}

// crossing says which resource an edge leads to from a resource, when a chain may cross it from there: from the end
// it reads from, and, when the chain goes either way, from the end it reads to.
func crossing(held *edge, from Ref, either bool) (Ref, bool) {
	switch {
	case held.from.key() == from.key():
		return held.to, true
	case either && held.to.key() == from.key():
		return held.from, true
	}
	return Ref{}, false
}

// chain finds the shortest chain of edges between two resources, crossing at most hops edges.
func (h *Host) chain(from, to Ref, at time.Time, hops int, either bool, relationships []string) ([]Ref, []*edge, bool) {
	steps := []step{{ref: from, prev: -1}}
	seen := map[string]bool{from.key(): true}
	edges := h.liveEdges(at, relationships)
	// The list of steps is the queue of the search, and it grows as the search goes.
	for i := 0; i < len(steps); i++ {
		if steps[i].ref.key() == to.key() {
			refs, via := unwind(steps, i)
			return refs, via, true
		}
		if depthOf(steps, i) == hops {
			continue
		}
		for _, held := range edges {
			if far, crossed := crossing(held, steps[i].ref, either); crossed && !seen[far.key()] && h.exists(far, at) {
				seen[far.key()] = true
				steps = append(steps, step{ref: far, via: held, prev: i})
			}
		}
	}
	return nil, nil, false
}

func (h *Host) chainOf(refs []Ref, via []*edge) ([]hostgraph.Node, []hostgraph.Edge) {
	nodes := make([]hostgraph.Node, len(refs))
	for i, ref := range refs {
		nodes[i] = hostgraph.Node{Resource: h.resourceOf(ref), Depth: i, State: hostgraph.NodeLive}
	}
	edges := make([]hostgraph.Edge, len(via))
	for i, held := range via {
		source, target := i, i+1
		if held.from.key() != refs[i].key() {
			source, target = i+1, i
		}
		edges[i] = hostgraph.Edge{
			Source:     source,
			Target:     target,
			Type:       held.rel,
			Label:      held.label,
			Sense:      hostgraph.SenseForward,
			Origin:     hostgraph.OriginStored,
			Attributes: held.attributes, From: held.start, To: held.end,
		}
	}
	return nodes, edges
}

// Path implements [hostgraph.Service].
func (h *Host) Path(_ context.Context, request hostgraph.PathRequest) (hostgraph.Path, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	from, err := h.target(request.From)
	if err != nil {
		return hostgraph.Path{}, err
	}
	to, err := h.target(request.To)
	if err != nil {
		return hostgraph.Path{}, err
	}
	at := h.at(request.At)
	hops := request.Hops
	if hops == 0 {
		hops = hostgraph.MaxPathHops
	}
	answer := hostgraph.Path{Page: h.page(false)}
	if !h.exists(from, at) || !h.exists(to, at) {
		return answer, nil
	}
	either := request.Direction == hostgraph.PathAny
	if refs, via, found := h.chain(from, to, at, hops, either, request.Relationships); found {
		answer.Found = true
		answer.Nodes, answer.Edges = h.chainOf(refs, via)
	}
	return answer, nil
}

// Explain implements [hostgraph.Service].
func (h *Host) Explain(_ context.Context, request hostgraph.ExplainRequest) (hostgraph.Explanation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	from, err := h.target(request.From)
	if err != nil {
		return hostgraph.Explanation{}, err
	}
	to, err := h.target(request.To)
	if err != nil {
		return hostgraph.Explanation{}, err
	}
	at := h.at(request.At)
	answer := hostgraph.Explanation{Page: h.page(false)}
	if !h.exists(from, at) || !h.exists(to, at) {
		answer.Reason = hostgraph.ExplainOutOfReach
		return answer, nil
	}
	hops := request.Hops
	if hops == 0 {
		hops = hostgraph.DefaultExplainHops
	}
	refs, via, found := h.chain(from, to, at, hops, true, nil)
	if !found {
		answer.Reason = hostgraph.ExplainUnrelated
		return answer, nil
	}
	answer.Related = true
	answer.Nodes, answer.Edges = h.chainOf(refs, via)
	return answer, nil
}

// Coverage implements [hostgraph.Service].
func (h *Host) Coverage(_ context.Context, request hostgraph.CoverageRequest) (hostgraph.CoverageResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.connection(request.Target.PluginID, request.Target.Connection); err != nil {
		return hostgraph.CoverageResult{}, err
	}
	types := map[string]time.Time{}
	for _, held := range h.sorted(request.Target.Connection) {
		first := held.versions[0].from
		if seen, ok := types[held.ref.Type]; !ok || first.Before(seen) {
			types[held.ref.Type] = first
		}
	}
	var wanted []string
	if len(request.Units) != 0 {
		for _, unit := range request.Units {
			wanted = append(wanted, unit.Type)
		}
	} else {
		for name := range types {
			if request.Type == "" || request.Type == name {
				wanted = append(wanted, name)
			}
		}
		slices.Sort(wanted)
	}
	answer := hostgraph.CoverageResult{Page: h.page(false)}
	for _, name := range wanted {
		covered := hostgraph.PopulationCoverage{
			Population: hostgraph.Population{Connection: request.Target.Connection, Type: name},
		}
		if first, observed := types[name]; observed {
			covered.FirstObserved, covered.ObservedSince = first, first
		}
		answer.Populations = append(answer.Populations, covered)
	}
	return answer, nil
}

// Catalog implements [hostgraph.Service].
func (h *Host) Catalog(_ context.Context, request hostgraph.CatalogRequest) (hostgraph.CatalogResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if request.Target.PluginID != "" && request.Target.PluginID != h.plugin {
		return hostgraph.CatalogResult{}, forbidden()
	}
	connections := []string{request.Target.Connection}
	if request.Target.Connection == "" {
		connections = nil
		for name := range h.connections {
			connections = append(connections, name)
		}
	} else if err := h.connection(request.Target.PluginID, request.Target.Connection); err != nil {
		return hostgraph.CatalogResult{}, err
	}
	types, relationships, labels := map[string]int{}, map[string]int{}, map[string]int{}
	for _, held := range h.records {
		if live := h.liveVersion(held, h.now); live != nil && slices.Contains(connections, held.ref.Connection) {
			types[held.ref.Type]++
			for label := range live.labels {
				labels[label]++
			}
		}
	}
	for _, held := range h.liveEdges(h.now, nil) {
		if slices.Contains(connections, held.from.Connection) {
			relationships[held.rel]++
		}
	}
	return hostgraph.CatalogResult{
		Page: h.page(false), Types: entries(types), Relationships: entries(relationships), LabelKeys: entries(labels),
	}, nil
}

func entries(counted map[string]int) []hostgraph.CatalogEntry {
	out := make([]hostgraph.CatalogEntry, 0, len(counted))
	for name, n := range counted {
		out = append(out, hostgraph.CatalogEntry{Name: name, Count: n})
	}
	slices.SortFunc(out, func(a, b hostgraph.CatalogEntry) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// ActionRuns implements [hostgraph.Service].
func (h *Host) ActionRuns(_ context.Context, request hostgraph.ActionRunsRequest) (hostgraph.ActionRunsResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var runs []hostgraph.ActionRun
	if request.Target.Reference != nil || request.Target.Handle != "" {
		ref, err := h.target(request.Target)
		if err != nil {
			return hostgraph.ActionRunsResult{}, err
		}
		runs = h.runsOf(ref, request)
	} else {
		if err := h.connection(request.Target.PluginID, request.Target.Connection); err != nil {
			return hostgraph.ActionRunsResult{}, err
		}
		runs = h.populationRuns(request)
	}
	list, next, err := paged(runs, request.Limit, hostgraph.MaxActionRuns, hostgraph.DefaultActionRuns, request.Cursor)
	if err != nil {
		return hostgraph.ActionRunsResult{}, err
	}
	return hostgraph.ActionRunsResult{Runs: list, Next: next}, nil
}

// runsOf lists the runs that touched one resource, newest first.
func (h *Host) runsOf(ref Ref, request hostgraph.ActionRunsRequest) []hostgraph.ActionRun {
	var out []hostgraph.ActionRun
	for i := len(h.runs) - 1; i >= 0; i-- {
		run := h.runs[i]
		refs := h.runRefs[run.RunID]
		at := slices.IndexFunc(refs, func(r Ref) bool { return r.key() == ref.key() })
		if at < 0 || (!request.From.IsZero() && run.Finished.Before(request.From)) ||
			(!request.To.IsZero() && !run.Finished.Before(request.To)) {
			continue
		}
		run.Role = roleTarget
		if at != 0 {
			run.Role, run.Disposition = roleAffected, dispositionAccepted
		}
		out = append(out, run)
	}
	return out
}

// populationRuns lists the runs that touched the populations of a connection, oldest first.
func (h *Host) populationRuns(request hostgraph.ActionRunsRequest) []hostgraph.ActionRun {
	selects := func(ref Ref) bool {
		if ref.Connection != request.Target.Connection {
			return false
		}
		return len(request.Units) == 0 ||
			slices.ContainsFunc(request.Units, func(unit hostgraph.Unit) bool { return unit.Type == ref.Type })
	}
	var out []hostgraph.ActionRun
	for i := range h.runs {
		run := h.runs[i]
		if (!request.From.IsZero() && !run.Finished.After(request.From)) ||
			(!request.To.IsZero() && run.Finished.After(request.To)) {
			continue
		}
		for j, ref := range h.runRefs[run.RunID] {
			if selects(ref) {
				link := hostgraph.RunLink{Resource: h.resourceOf(ref), Role: roleTarget}
				if j != 0 {
					link.Role, link.Disposition = roleAffected, dispositionAccepted
				}
				run.Links = append(run.Links, link)
			}
		}
		if len(run.Links) != 0 {
			out = append(out, run)
		}
	}
	return out
}
