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
	if request.PluginID == "" && request.Connection == "" {
		if !h.readsAny("") {
			return hostgraph.Info{}, forbidden()
		}
		return info, nil
	}
	if err := h.connection(request.PluginID, request.Connection); err != nil {
		return hostgraph.Info{}, err
	}
	if !h.recorded(Ref{Connection: request.Connection}) {
		return hostgraph.Info{Reason: hostgraph.ReasonOff}, nil
	}
	for _, held := range h.records {
		if held.ref.Connection == request.Connection && h.recorded(held.ref) && len(held.versions) != 0 {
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
		if !h.recorded(held.from) || !h.recorded(held.to) ||
			held.start.After(at) || (!held.end.IsZero() && !held.end.After(at)) {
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
	seen   map[string]bool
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
		key := far.key()
		if s.seen[key] {
			continue
		}
		s.seen[key] = true
		depth, known := s.result.depth[key]
		if !known && len(s.result.refs) >= s.limit {
			s.result.causes = appendOnce(s.result.causes, hostgraph.CauseNodes)
			continue
		}
		if !known {
			s.result.refs = append(s.result.refs, far)
		}
		if !known || level < abs(depth) {
			s.result.depth[key] = s.sign * level
		}
		next = append(next, far)
	}
	return next
}

func (s *sweeper) run(root Ref, levels int) []Ref {
	if levels == 0 {
		return nil
	}
	s.seen = map[string]bool{root.key(): true}
	frontier := []Ref{root}
	for level := 1; level <= levels; level++ {
		var next []Ref
		for _, current := range frontier {
			next = append(next, s.step(current, level)...)
		}
		frontier = next
	}
	return frontier
}

// Check the frontier only after both sweeps: the other direction may already have reached the far end.
func (s *sweeper) cut(frontier []Ref) bool {
	for _, current := range frontier {
		for _, held := range s.edges {
			near, far := held.from, held.to
			if s.sign < 0 {
				near, far = far, near
			}
			if _, reached := s.result.depth[far.key()]; !reached && near.key() == current.key() && s.host.exists(far, s.at) {
				return true
			}
		}
	}
	return false
}

// walk reads the neighbourhood of a resource: down follows an edge from the resource it reads from, up the other way.
func (h *Host) walk(root Ref, at time.Time, up, down int, relationships []string, limit int) walkResult {
	result := walkResult{refs: []Ref{root}, depth: map[string]int{root.key(): 0}}
	edges := h.liveEdges(at, relationships)
	forward := sweeper{host: h, result: &result, edges: edges, at: at, sign: 1, limit: limit}
	reverse := forward
	reverse.sign = -1
	bottom, top := forward.run(root, down), reverse.run(root, up)
	if forward.cut(bottom) || reverse.cut(top) {
		result.causes = append([]hostgraph.Cause{hostgraph.CauseDepth}, result.causes...)
	}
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
		id := h.objectAt(ref, at)
		node := hostgraph.Node{
			Resource: h.resourceOf(id),
			Depth:    walked.depth[ref.key()],
			State:    h.stateNow(id),
		}
		if len(names) != 0 {
			node.Attributes = facts(h.liveVersion(h.records[ref.key()], at), names)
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
			Sense: hostgraph.SenseForward, Origin: hostgraph.OriginStored, From: held.start, To: held.end,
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
	at := h.at(request.At)
	root, err := h.target(request.Target, at)
	if err != nil {
		return hostgraph.Neighbourhood{}, err
	}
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
	if !h.certified && (request.Counts || len(request.Attributes) != 0) {
		answer.Settled = time.Time{}
	}
	if request.Counts {
		answer.Counts = &hostgraph.Counts{Reason: hostgraph.CountNotCounted}
		if h.certified {
			answer.Counts = h.firstHop(root, at, request.Relationships, request.CountBy)
		}
	}
	return answer, nil
}

// firstHop counts the resources one relationship away from a resource: each is counted once.
func (h *Host) firstHop(root Ref, at time.Time, relationships []string, by string) *hostgraph.Counts {
	seen := map[string]bool{root.key(): true}
	counts := map[hostgraph.RelationshipCount]int{}
	values := map[string]int{}
	out := &hostgraph.Counts{Total: &hostgraph.Count{}}
	for _, held := range h.liveEdges(at, relationships) {
		far, direction := held.to, hostgraph.CountDown
		if held.to.key() == root.key() {
			far, direction = held.from, hostgraph.CountUp
		} else if held.from.key() != root.key() {
			continue
		}
		live := h.liveVersion(h.records[far.key()], at)
		if seen[far.key()] || live == nil {
			continue
		}
		seen[far.key()] = true
		out.Total.N++
		if by != "" {
			value := live.facts[by]
			position, known := values[string(value)]
			if !known {
				position = len(out.ByAttribute)
				values[string(value)] = position
				out.ByAttribute = append(out.ByAttribute, hostgraph.AttributeCount{Value: value})
			}
			out.ByAttribute[position].Count.N++
		}
		key := hostgraph.RelationshipCount{
			Relationship: held.rel,
			Sense:        hostgraph.SenseForward,
			Direction:    direction,
			Type:         far.Type,
		}
		position, known := counts[key]
		if !known {
			position = len(out.ByRelationship)
			counts[key] = position
			out.ByRelationship = append(out.ByRelationship, key)
		}
		out.ByRelationship[position].Count.N++
	}
	return out
}

// History implements [hostgraph.Service].
func (h *Host) History(_ context.Context, request hostgraph.HistoryRequest) (hostgraph.HistoryResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pos, err := h.historyPosition(request)
	if err != nil {
		return hostgraph.HistoryResult{}, err
	}
	end := h.now
	if !request.To.IsZero() {
		end = request.To.Truncate(time.Microsecond).Add(-time.Microsecond)
	}
	ref, err := h.target(request.Target, end)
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
		h, pos, versions, request.Limit, hostgraph.MaxHistoryVersions, hostgraph.DefaultHistoryVersions,
	)
	if err != nil {
		return hostgraph.HistoryResult{}, err
	}
	page := h.page(false)
	page.Next = next
	return hostgraph.HistoryResult{Page: page, Versions: list}, nil
}

// Diff implements [hostgraph.Service].
func (h *Host) Diff(_ context.Context, request hostgraph.DiffRequest) (hostgraph.Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	to := h.at(request.To)
	id, err := h.recordedObject(request.Target)
	if err != nil {
		return hostgraph.Changes{}, err
	}
	if h.stale(id, request.From) || h.stale(id, to) {
		return hostgraph.Changes{}, notFound()
	}
	root := id.ref
	earlier := h.walk(
		root,
		request.From,
		request.Up,
		request.Down,
		request.Relationships,
		hostgraph.MaxNeighbourhoodNodes,
	)
	later := h.walk(root, to, request.Up, request.Down, request.Relationships, hostgraph.MaxNeighbourhoodNodes)
	// A resource is as far from the root as the nearer of the two instants has it: one that only the earlier instant
	// reaches (it was removed since) keeps the distance it had there.
	scope := unionScope(earlier, later, request.Relationships)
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
					Resource: h.resourceAt(ref, to),
					Depth:    scope.depths[ref.key()],
				},
			)
		}
	}
	answer.Edges = h.diffEdges(earlier, later, to, scope)
	if request.Runs {
		for _, run := range h.runs {
			if run.action.Finished.After(request.From) && !run.action.Finished.After(to) {
				h.addRun(&answer, run, scope.selects)
			}
		}
	}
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

func (h *Host) diffEdges(earlier, later walkResult, to time.Time, scope changeScope) []hostgraph.EdgeChange {
	var out []hostgraph.EdgeChange
	for _, held := range later.edges {
		if !slices.Contains(earlier.edges, held) {
			change := h.edgeChange(held, hostgraph.ChangeAdded, to)
			change.Depth = scope.edgeDepth(held)
			out = append(out, *change)
		}
	}
	for _, held := range earlier.edges {
		if !slices.Contains(later.edges, held) {
			change := h.edgeChange(held, hostgraph.ChangeRemoved, to)
			change.Depth = scope.edgeDepth(held)
			out = append(out, *change)
		}
	}
	return out
}

// Find implements [hostgraph.Service].
func (h *Host) Find(_ context.Context, request hostgraph.FindRequest) (hostgraph.Matches, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pos, err := h.findPosition(request)
	if err != nil {
		return hostgraph.Matches{}, err
	}
	if err = h.historyOf(request.Target); err != nil {
		return hostgraph.Matches{}, err
	}
	if request.Type != "" && !h.recorded(Ref{Connection: request.Target.Connection, Type: request.Type}) {
		return hostgraph.Matches{}, notFound()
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
		h, pos, found, request.Limit, hostgraph.MaxFindResults, hostgraph.DefaultFindResults,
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
		if held.ref.Connection == connection && h.recorded(held.ref) {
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
	if !scopeMatches(request.Scope, ref.Scope) {
		return hostgraph.Match{}, false
	}
	live := h.liveVersion(held, at)
	if live == nil && !request.IncludeRemoved {
		return hostgraph.Match{}, false
	}
	shown := live
	if shown == nil {
		shown = newest(held, at)
		if shown == nil {
			return hostgraph.Match{}, false
		}
	}
	for label, value := range request.Labels {
		if got, exists := shown.labels[label]; !exists || got != value {
			return hostgraph.Match{}, false
		}
	}
	// A match names the resource by its address alone: the history's match holds no incarnation. The state is the one
	// the matched object has now.
	match := hostgraph.Match{
		Resource: h.resourceOf(object{ref: ref}),
		State:    h.stateNow(object{ref: ref, incarnation: shown.incarnation}),
	}
	if len(request.Attributes) != 0 {
		match.Attributes = facts(shown, request.Attributes)
	}
	if live == nil {
		match.Removed, match.RemovedAt = true, shown.to
	}
	return match, true
}

func (h *Host) countTypes(request hostgraph.FindRequest, at time.Time) hostgraph.Matches {
	answer := hostgraph.Matches{Page: h.page(false)}
	seen := make(map[string]bool)
	for _, typeName := range request.Count.Types {
		if seen[typeName] {
			continue
		}
		seen[typeName] = true
		row := hostgraph.CountRow{Plugin: h.plugin, Connection: request.Target.Connection, Type: typeName}
		switch {
		case !h.recorded(Ref{Connection: row.Connection, Type: typeName}):
			row.Reason = hostgraph.CountNeverRecorded
		case !h.certified:
			row.Reason = hostgraph.CountNotCounted
		default:
			row.Count = &hostgraph.Count{}
			for _, held := range h.records {
				if held.ref.Connection == row.Connection && held.ref.Type == typeName &&
					scopeMatches(request.Scope, held.ref.Scope) && h.liveVersion(held, at) != nil {
					row.Count.N++
				}
			}
		}
		if row.Count == nil {
			answer.Settled = time.Time{}
		}
		answer.Counts = append(answer.Counts, row)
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
func (h *Host) chain(from, to Ref, at time.Time, hops int, either bool, relationships []string) walkResult {
	var result walkResult
	steps := []step{{ref: from, prev: -1}}
	seen := map[string]bool{from.key(): true}
	edges := h.liveEdges(at, relationships)
	// The list of steps is the queue of the search, and it grows as the search goes.
	for i := 0; i < len(steps); i++ {
		if steps[i].ref.key() == to.key() {
			refs, via := unwind(steps, i)
			return walkResult{refs: refs, edges: via}
		}
		last := depthOf(steps, i) == hops
		for _, held := range edges {
			far, crossed := crossing(held, steps[i].ref, either)
			if !crossed || seen[far.key()] || !h.exists(far, at) {
				continue
			}
			if last {
				result.causes = []hostgraph.Cause{hostgraph.CauseDepth}
				break
			}
			seen[far.key()] = true
			steps = append(steps, step{ref: far, via: held, prev: i})
		}
	}
	return result
}

func (h *Host) chainOf(chain walkResult, at time.Time) ([]hostgraph.Node, []hostgraph.Edge) {
	nodes := make([]hostgraph.Node, len(chain.refs))
	for i, ref := range chain.refs {
		id := h.objectAt(ref, at)
		nodes[i] = hostgraph.Node{Resource: h.resourceOf(id), Depth: i, State: h.stateNow(id)}
	}
	return nodes, h.edgesOf(chain)
}

// Resolve both ends before comparing their connections: resolving normalises the plugin (an empty plugin and the
// plugin of this host are one, and any other is FORBIDDEN) and opens handles, which the request validator of the SDK
// cannot do.
func (h *Host) ends(left, right hostgraph.Target, at time.Time) (Ref, Ref, error) {
	from, err := h.resolve(left)
	if err != nil {
		return Ref{}, Ref{}, err
	}
	to, err := h.resolve(right)
	if err != nil {
		return Ref{}, Ref{}, err
	}
	if from.ref.Connection != to.ref.Connection {
		return Ref{}, Ref{}, differentConnections()
	}
	if err = h.requireRecording(from.ref.Connection); err != nil {
		return Ref{}, Ref{}, err
	}
	if !h.recorded(from.ref) || !h.recorded(to.ref) || h.stale(from, at) || h.stale(to, at) {
		return Ref{}, Ref{}, notFound()
	}
	return from.ref, to.ref, nil
}

// Path implements [hostgraph.Service].
func (h *Host) Path(_ context.Context, request hostgraph.PathRequest) (hostgraph.Path, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := h.at(request.At)
	from, to, err := h.ends(request.From, request.To, at)
	if err != nil {
		return hostgraph.Path{}, err
	}
	hops := request.Hops
	if hops == 0 {
		hops = hostgraph.MaxPathHops
	}
	answer := hostgraph.Path{Page: h.page(false)}
	if !h.exists(from, at) || !h.exists(to, at) {
		return answer, nil
	}
	either := request.Direction == hostgraph.PathAny
	chain := h.chain(from, to, at, hops, either, request.Relationships)
	answer.Page = h.walkTruncation(chain)
	answer.Found = len(chain.refs) != 0
	answer.Nodes, answer.Edges = h.chainOf(chain, at)
	return answer, nil
}

// Explain implements [hostgraph.Service].
func (h *Host) Explain(_ context.Context, request hostgraph.ExplainRequest) (hostgraph.Explanation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := h.at(request.At)
	from, to, err := h.ends(request.From, request.To, at)
	if err != nil {
		return hostgraph.Explanation{}, err
	}
	answer := hostgraph.Explanation{Page: h.page(false)}
	if !h.exists(from, at) || !h.exists(to, at) {
		answer.Reason = hostgraph.ExplainOutOfReach
		return answer, nil
	}
	hops := request.Hops
	if hops == 0 {
		hops = hostgraph.DefaultExplainHops
	}
	chain := h.chain(from, to, at, hops, true, nil)
	answer.Page = h.walkTruncation(chain)
	if len(chain.refs) == 0 {
		answer.Reason = hostgraph.ExplainUnrelated
		return answer, nil
	}
	answer.Related = true
	answer.Nodes, answer.Edges = h.chainOf(chain, at)
	return answer, nil
}

// Coverage implements [hostgraph.Service].
func (h *Host) Coverage(_ context.Context, request hostgraph.CoverageRequest) (hostgraph.CoverageResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.historyOf(request.Target); err != nil {
		return hostgraph.CoverageResult{}, err
	}
	answer := hostgraph.CoverageResult{Page: h.page(false)}
	records := h.sorted(request.Target.Connection)
	if len(request.Units) > 0 {
		for _, unit := range request.Units {
			pop := hostgraph.Population{Connection: request.Target.Connection, Type: unit.Type, Scope: scopeKey(unit.Scope)}
			covered := hostgraph.PopulationCoverage{Population: pop}
			for _, held := range records {
				if held.ref.Type == unit.Type && scopeMatches(unit.Scope, held.ref.Scope) {
					observe(&covered, held.versions[0].from)
				}
			}
			answer.Populations = append(answer.Populations, covered)
		}
		return answer, nil
	}
	for _, held := range records {
		if request.Type != "" && request.Type != held.ref.Type {
			continue
		}
		pop := hostgraph.Population{Connection: held.ref.Connection, Type: held.ref.Type, Scope: scopeKey(held.ref.Scope)}
		n := len(answer.Populations)
		if n == 0 || answer.Populations[n-1].Population != pop {
			answer.Populations = append(answer.Populations, hostgraph.PopulationCoverage{Population: pop})
		}
		observe(&answer.Populations[len(answer.Populations)-1], held.versions[0].from)
	}
	return answer, nil
}

func observe(coverage *hostgraph.PopulationCoverage, first time.Time) {
	if coverage.FirstObserved.IsZero() || first.Before(coverage.FirstObserved) {
		coverage.FirstObserved, coverage.ObservedSince = first, first
	}
}

// Catalog implements [hostgraph.Service].
func (h *Host) Catalog(_ context.Context, request hostgraph.CatalogRequest) (hostgraph.CatalogResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	connections := []string{request.Target.Connection}
	if request.Target.Connection == "" && request.Target.PluginID == "" {
		if err := h.requireRecording(""); err != nil {
			return hostgraph.CatalogResult{}, err
		}
		connections = nil
		for name := range h.connections {
			connections = append(connections, name)
		}
	} else if err := h.historyOf(request.Target); err != nil {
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
