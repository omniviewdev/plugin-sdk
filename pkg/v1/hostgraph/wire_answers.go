package hostgraph

import (
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// The answers, from Go to the wire (the server, for the answer of the host's service) and back (the client). The
// client holds an answer to what the contract says before a plugin sees it: a word it does not know, an instant out of
// range, an edge that names a node the answer lacks and a negative count are the host's fault.

func (i Info) proto() *pb.InfoResponse {
	return &pb.InfoResponse{
		Available: i.Available, Reason: string(i.Reason), Version: i.Version, HistoryStart: timestamp(i.HistoryStart),
		Promptness: i.Promptness, Skipped: each(i.Skipped, Skipped.proto),
	}
}

func infoFrom(p *pb.InfoResponse) (Info, error) {
	reason, err := closed[UnavailableReason](p.GetReason(), "reason of an unavailable history", true)
	if err != nil {
		return Info{}, err
	}
	skipped, err := eachFrom(p.GetSkipped(), skippedFrom)
	if err != nil {
		return Info{}, err
	}
	start, err := instant(p.GetHistoryStart(), "the start of the history")
	return Info{
		Available:    p.GetAvailable(),
		Reason:       reason,
		Version:      p.GetVersion(),
		HistoryStart: start,
		Promptness:   p.GetPromptness(),
		Skipped:      skipped,
	}, err
}

func (n Neighbourhood) proto() *pb.NeighbourhoodResponse {
	return &pb.NeighbourhoodResponse{
		Page:   n.Page.proto(),
		Nodes:  each(n.Nodes, Node.proto),
		Edges:  each(n.Edges, Edge.proto),
		Counts: n.Counts.proto(),
	}
}

func neighbourhoodFrom(p *pb.NeighbourhoodResponse) (Neighbourhood, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return Neighbourhood{}, err
	}
	nodes, edges, err := graphFrom(p.GetNodes(), p.GetEdges())
	if err != nil {
		return Neighbourhood{}, err
	}
	counts, err := countsFrom(p.GetCounts())
	return Neighbourhood{Page: page, Nodes: nodes, Edges: edges, Counts: counts}, err
}

func (v ResourceVersion) proto() *pb.Version {
	return &pb.Version{
		From:           timestamp(v.From),
		FromGap:        timestamp(v.FromGap),
		To:             timestamp(v.To),
		ToGap:          timestamp(v.ToGap),
		Incarnation:    v.Incarnation,
		Labels:         v.Labels,
		WithheldLabels: v.WithheldLabels,
		Attributes:     string(v.Attributes),
		EndReason:      string(v.EndReason),
		SourceRevision: v.SourceRevision,
		EventTime:      timestamp(v.EventTime),
		EndEventTime:   timestamp(v.EndEventTime),
	}
}

func versionFrom(p *pb.Version) (ResourceVersion, error) {
	ends, err := instants(
		"an instant of a version",
		p.GetFrom(),
		p.GetFromGap(),
		p.GetTo(),
		p.GetToGap(),
		p.GetEventTime(),
		p.GetEndEventTime(),
	)
	if err != nil {
		return ResourceVersion{}, err
	}
	reason, err := closed[EndReason](p.GetEndReason(), "reason a version ended", true)
	if err != nil {
		return ResourceVersion{}, err
	}
	attributes, err := rawJSON(p.GetAttributes(), "the facts of a version")
	if err != nil {
		return ResourceVersion{}, err
	}
	version := ResourceVersion{
		From:           ends[0],
		FromGap:        ends[1],
		To:             ends[2],
		ToGap:          ends[3],
		Incarnation:    p.GetIncarnation(),
		WithheldLabels: nilIfEmpty(p.GetWithheldLabels()),
		Attributes:     attributes,
		EndReason:      reason,
		SourceRevision: p.GetSourceRevision(),
		EventTime:      ends[4],
		EndEventTime:   ends[5],
	}
	if len(p.GetLabels()) != 0 {
		version.Labels = p.GetLabels()
	}
	return version, nil
}

func (h HistoryResult) proto() *pb.HistoryResponse {
	return &pb.HistoryResponse{
		Page:     h.Page.proto(),
		Versions: each(h.Versions, ResourceVersion.proto),
		Count:    optionalCountProto(h.Count),
	}
}

func historyResultFrom(p *pb.HistoryResponse) (HistoryResult, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return HistoryResult{}, err
	}
	versions, err := eachFrom(p.GetVersions(), versionFrom)
	if err != nil {
		return HistoryResult{}, err
	}
	count, err := optionalCountFrom(p.GetCount())
	return HistoryResult{Page: page, Versions: versions, Count: count}, err
}

func (c NodeChange) proto() *pb.NodeChange {
	return &pb.NodeChange{
		Kind:     string(c.Kind),
		At:       timestamp(c.At),
		AtGap:    timestamp(c.AtGap),
		Resource: c.Resource.proto(),
		Depth:    int64(c.Depth),
	}
}

func nodeChangeFrom(p *pb.NodeChange) (NodeChange, error) {
	kind, err := closed[ChangeKind](p.GetKind(), "kind of a change", false)
	if err != nil {
		return NodeChange{}, err
	}
	ends, err := instants("the instant of a change", p.GetAt(), p.GetAtGap())
	if err != nil {
		return NodeChange{}, err
	}
	resource, err := resourceFrom(p.GetResource())
	return NodeChange{Kind: kind, At: ends[0], AtGap: ends[1], Resource: resource, Depth: toInt(p.GetDepth())}, err
}

func (c EdgeChange) proto() *pb.EdgeChange {
	return &pb.EdgeChange{
		Kind:   string(c.Kind),
		At:     timestamp(c.At),
		AtGap:  timestamp(c.AtGap),
		Source: c.Source.proto(),
		Target: c.Target.proto(),
		Type:   c.Type,
		Label:  c.Label,
		Sense:  string(c.Sense),
		Origin: string(c.Origin),
		Depth:  int64(c.Depth),
	}
}

func edgeChangeFrom(p *pb.EdgeChange) (EdgeChange, error) {
	kind, err := closed[ChangeKind](p.GetKind(), "kind of a change", false)
	if err != nil {
		return EdgeChange{}, err
	}
	sense, err := closed[Sense](p.GetSense(), "sense of an edge", false)
	if err != nil {
		return EdgeChange{}, err
	}
	origin, err := closed[Origin](p.GetOrigin(), "origin of an edge", false)
	if err != nil {
		return EdgeChange{}, err
	}
	ends, err := instants("the instant of a change", p.GetAt(), p.GetAtGap())
	if err != nil {
		return EdgeChange{}, err
	}
	source, err := resourceFrom(p.GetSource())
	if err != nil {
		return EdgeChange{}, err
	}
	target, err := resourceFrom(p.GetTarget())
	return EdgeChange{
		Kind:   kind,
		At:     ends[0],
		AtGap:  ends[1],
		Source: source,
		Target: target,
		Type:   p.GetType(),
		Label:  p.GetLabel(),
		Sense:  sense,
		Origin: origin, Depth: toInt(p.GetDepth()),
	}, err
}

func (l RunLink) proto() *pb.RunLink {
	return &pb.RunLink{Resource: l.Resource.proto(), Role: l.Role, Disposition: l.Disposition}
}

func runLinkFrom(p *pb.RunLink) (RunLink, error) {
	resource, err := resourceFrom(p.GetResource())
	return RunLink{Resource: resource, Role: p.GetRole(), Disposition: p.GetDisposition()}, err
}

func (r RunChange) proto() *pb.RunChange {
	return &pb.RunChange{
		RunId:     r.RunID,
		ActionId:  r.ActionID,
		ActorKind: r.ActorKind,
		Started:   timestamp(r.Started),
		Finished:  timestamp(r.Finished),
		Outcome:   r.Outcome, Incomplete: r.Incomplete, Links: each(r.Links, RunLink.proto),
	}
}

func runChangeFrom(p *pb.RunChange) (RunChange, error) {
	ends, err := instants("the instant of a run", p.GetStarted(), p.GetFinished())
	if err != nil {
		return RunChange{}, err
	}
	links, err := eachFrom(p.GetLinks(), runLinkFrom)
	return RunChange{
		RunID:      p.GetRunId(),
		ActionID:   p.GetActionId(),
		ActorKind:  p.GetActorKind(),
		Started:    ends[0],
		Finished:   ends[1],
		Outcome:    p.GetOutcome(),
		Incomplete: p.GetIncomplete(), Links: links,
	}, err
}

func (r ChangeRun) proto() *pb.ChangeRun {
	return &pb.ChangeRun{Run: r.RunChange.proto(), At: timestamp(r.At)}
}

func changeRunFrom(p *pb.ChangeRun) (ChangeRun, error) {
	run, err := runChangeFrom(p.GetRun())
	if err != nil {
		return ChangeRun{}, err
	}
	at, err := instant(p.GetAt(), "the instant of a run")
	return ChangeRun{RunChange: run, At: at}, err
}

func optionalTruncationProto(t *Truncation) *pb.Truncation {
	if t == nil {
		return nil
	}
	return t.proto()
}

func optionalTruncationFrom(p *pb.Truncation) (*Truncation, error) {
	if p == nil {
		return nil, nil //nolint:nilnil // No truncation is a value: the answer says the runs were not cut.
	}
	truncation, err := truncationFrom(p)
	return &truncation, err
}

func (c Changes) proto() *pb.ChangesResponse {
	return &pb.ChangesResponse{
		Page:          c.Page.proto(),
		Nodes:         each(c.Nodes, NodeChange.proto),
		Edges:         each(c.Edges, EdgeChange.proto),
		Runs:          each(c.Runs, ChangeRun.proto),
		RunTruncation: optionalTruncationProto(c.RunTruncation),
	}
}

func changesFrom(p *pb.ChangesResponse) (Changes, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return Changes{}, err
	}
	nodes, err := eachFrom(p.GetNodes(), nodeChangeFrom)
	if err != nil {
		return Changes{}, err
	}
	edges, err := eachFrom(p.GetEdges(), edgeChangeFrom)
	if err != nil {
		return Changes{}, err
	}
	runs, err := eachFrom(p.GetRuns(), changeRunFrom)
	if err != nil {
		return Changes{}, err
	}
	truncation, err := optionalTruncationFrom(p.GetRunTruncation())
	return Changes{Page: page, Nodes: nodes, Edges: edges, Runs: runs, RunTruncation: truncation}, err
}

func (m Match) proto() *pb.Match {
	return &pb.Match{
		Resource: m.Resource.proto(), State: string(m.State), Removed: m.Removed, RemovedAt: timestamp(m.RemovedAt),
		RemovedGap: timestamp(m.RemovedGap), Attributes: string(m.Attributes),
	}
}

func matchFrom(p *pb.Match) (Match, error) {
	resource, err := resourceFrom(p.GetResource())
	if err != nil {
		return Match{}, err
	}
	state, err := closed[NodeState](p.GetState(), "state of a match", false)
	if err != nil {
		return Match{}, err
	}
	ends, err := instants("the instant a match was removed", p.GetRemovedAt(), p.GetRemovedGap())
	if err != nil {
		return Match{}, err
	}
	attributes, err := rawJSON(p.GetAttributes(), "the facts of a match")
	return Match{
		Resource:   resource,
		State:      state,
		Removed:    p.GetRemoved(),
		RemovedAt:  ends[0],
		RemovedGap: ends[1],
		Attributes: attributes,
	}, err
}

func (r CountRow) proto() *pb.CountRow {
	return &pb.CountRow{
		Plugin:     r.Plugin,
		Connection: r.Connection,
		Type:       r.Type,
		Count:      optionalCountProto(r.Count),
		Reason:     string(r.Reason),
	}
}

func countRowFrom(p *pb.CountRow) (CountRow, error) {
	count, err := optionalCountFrom(p.GetCount())
	if err != nil {
		return CountRow{}, err
	}
	reason, err := countReason(p.GetReason(), count)
	return CountRow{
		Plugin:     p.GetPlugin(),
		Connection: p.GetConnection(),
		Type:       p.GetType(),
		Count:      count,
		Reason:     reason,
	}, err
}

func (m Matches) proto() *pb.FindResponse {
	return &pb.FindResponse{
		Page:    m.Page.proto(),
		Matches: each(m.Matches, Match.proto),
		Counts:  each(m.Counts, CountRow.proto),
	}
}

func matchesFrom(p *pb.FindResponse) (Matches, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return Matches{}, err
	}
	matches, err := eachFrom(p.GetMatches(), matchFrom)
	if err != nil {
		return Matches{}, err
	}
	counts, err := eachFrom(p.GetCounts(), countRowFrom)
	return Matches{Page: page, Matches: matches, Counts: counts}, err
}

func (r Path) proto() *pb.PathResponse {
	return &pb.PathResponse{
		Page:  r.Page.proto(),
		Found: r.Found,
		Nodes: each(r.Nodes, Node.proto),
		Edges: each(r.Edges, Edge.proto),
	}
}

func pathFrom(p *pb.PathResponse) (Path, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return Path{}, err
	}
	nodes, edges, err := graphFrom(p.GetNodes(), p.GetEdges())
	return Path{Page: page, Found: p.GetFound(), Nodes: nodes, Edges: edges}, err
}

func (e Explanation) proto() *pb.ExplainResponse {
	return &pb.ExplainResponse{
		Page:    e.Page.proto(),
		Related: e.Related,
		Reason:  string(e.Reason),
		Nodes:   each(e.Nodes, Node.proto),
		Edges:   each(e.Edges, Edge.proto),
	}
}

func explanationFrom(p *pb.ExplainResponse) (Explanation, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return Explanation{}, err
	}
	reason, err := closed[ExplainReason](p.GetReason(), "reason two resources are not related", true)
	if err != nil {
		return Explanation{}, err
	}
	nodes, edges, err := graphFrom(p.GetNodes(), p.GetEdges())
	return Explanation{Page: page, Related: p.GetRelated(), Reason: reason, Nodes: nodes, Edges: edges}, err
}

func (g Gap) proto() *pb.Gap { return &pb.Gap{From: timestamp(g.From), To: timestamp(g.To)} }

func gapFrom(p *pb.Gap) (Gap, error) {
	ends, err := instants("an instant of a gap", p.GetFrom(), p.GetTo())
	if err != nil {
		return Gap{}, err
	}
	return Gap{From: ends[0], To: ends[1]}, nil
}

func (c PopulationCoverage) proto() *pb.PopulationCoverage {
	return &pb.PopulationCoverage{
		Population:    c.Population.proto(),
		FirstObserved: timestamp(c.FirstObserved),
		ObservedSince: timestamp(c.ObservedSince),
		Gaps:          each(c.Gaps, Gap.proto),
	}
}

func populationCoverageFrom(p *pb.PopulationCoverage) (PopulationCoverage, error) {
	ends, err := instants("an instant of a coverage", p.GetFirstObserved(), p.GetObservedSince())
	if err != nil {
		return PopulationCoverage{}, err
	}
	gaps, err := eachFrom(p.GetGaps(), gapFrom)
	return PopulationCoverage{
		Population: populationFrom(p.GetPopulation()), FirstObserved: ends[0], ObservedSince: ends[1], Gaps: gaps,
	}, err
}

func (c CoverageResult) proto() *pb.CoverageResponse {
	return &pb.CoverageResponse{Page: c.Page.proto(), Populations: each(c.Populations, PopulationCoverage.proto)}
}

func coverageResultFrom(p *pb.CoverageResponse) (CoverageResult, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return CoverageResult{}, err
	}
	populations, err := eachFrom(p.GetPopulations(), populationCoverageFrom)
	return CoverageResult{Page: page, Populations: populations}, err
}

func (e CatalogEntry) proto() *pb.CatalogEntry {
	return &pb.CatalogEntry{Name: e.Name, Count: int64(e.Count)}
}

func catalogEntryFrom(p *pb.CatalogEntry) (CatalogEntry, error) {
	if p.GetCount() < 0 {
		return CatalogEntry{}, wireError("a count is negative")
	}
	return CatalogEntry{Name: p.GetName(), Count: toInt(p.GetCount())}, nil
}

func (c CatalogResult) proto() *pb.CatalogResponse {
	return &pb.CatalogResponse{
		Page:          c.Page.proto(),
		Types:         each(c.Types, CatalogEntry.proto),
		Relationships: each(c.Relationships, CatalogEntry.proto),
		LabelKeys:     each(c.LabelKeys, CatalogEntry.proto),
	}
}

func catalogResultFrom(p *pb.CatalogResponse) (CatalogResult, error) {
	page, err := pageFrom(p.GetPage())
	if err != nil {
		return CatalogResult{}, err
	}
	types, err := eachFrom(p.GetTypes(), catalogEntryFrom)
	if err != nil {
		return CatalogResult{}, err
	}
	relationships, err := eachFrom(p.GetRelationships(), catalogEntryFrom)
	if err != nil {
		return CatalogResult{}, err
	}
	labelKeys, err := eachFrom(p.GetLabelKeys(), catalogEntryFrom)
	return CatalogResult{Page: page, Types: types, Relationships: relationships, LabelKeys: labelKeys}, err
}

func (o *ActionOrigin) proto() *pb.ActionOrigin {
	if o == nil {
		return nil
	}
	return &pb.ActionOrigin{
		Kind:         o.Kind,
		CheckId:      o.CheckID,
		CheckVersion: o.CheckVersion,
		FindingId:    o.FindingID,
		FixId:        o.FixID,
		OfRun:        o.OfRun,
	}
}

func actionOriginFrom(p *pb.ActionOrigin) *ActionOrigin {
	if p == nil {
		return nil
	}
	return &ActionOrigin{
		Kind:         p.GetKind(),
		CheckID:      p.GetCheckId(),
		CheckVersion: p.GetCheckVersion(),
		FindingID:    p.GetFindingId(),
		FixID:        p.GetFixId(),
		OfRun:        p.GetOfRun(),
	}
}

func (r ActionRun) proto() *pb.ActionRun {
	return &pb.ActionRun{
		RunId:       r.RunID,
		ActionId:    r.ActionID,
		ActorKind:   r.ActorKind,
		Origin:      r.Origin.proto(),
		Started:     timestamp(r.Started),
		Finished:    timestamp(r.Finished),
		Outcome:     r.Outcome,
		Role:        r.Role,
		Disposition: r.Disposition,
		Incomplete:  r.Incomplete,
		Links:       each(r.Links, RunLink.proto),
	}
}

func actionRunFrom(p *pb.ActionRun) (ActionRun, error) {
	ends, err := instants("the instant of a run", p.GetStarted(), p.GetFinished())
	if err != nil {
		return ActionRun{}, err
	}
	links, err := eachFrom(p.GetLinks(), runLinkFrom)
	return ActionRun{
		RunID:       p.GetRunId(),
		ActionID:    p.GetActionId(),
		ActorKind:   p.GetActorKind(),
		Origin:      actionOriginFrom(p.GetOrigin()),
		Started:     ends[0],
		Finished:    ends[1],
		Outcome:     p.GetOutcome(),
		Role:        p.GetRole(),
		Disposition: p.GetDisposition(),
		Incomplete:  p.GetIncomplete(),
		Links:       links,
	}, err
}

func (r ActionRunsResult) proto() *pb.ActionRunsResponse {
	return &pb.ActionRunsResponse{
		Runs:       each(r.Runs, ActionRun.proto),
		Next:       r.Next,
		Settled:    timestamp(r.Settled),
		Truncation: optionalTruncationProto(r.Truncation),
		Skipped:    each(r.Skipped, Skipped.proto),
	}
}

func actionRunsResultFrom(p *pb.ActionRunsResponse) (ActionRunsResult, error) {
	runs, err := eachFrom(p.GetRuns(), actionRunFrom)
	if err != nil {
		return ActionRunsResult{}, err
	}
	settled, err := instant(p.GetSettled(), "the settled instant")
	if err != nil {
		return ActionRunsResult{}, err
	}
	truncation, err := optionalTruncationFrom(p.GetTruncation())
	if err != nil {
		return ActionRunsResult{}, err
	}
	skipped, err := eachFrom(p.GetSkipped(), skippedFrom)
	return ActionRunsResult{
		Runs:       runs,
		Next:       p.GetNext(),
		Settled:    settled,
		Truncation: truncation,
		Skipped:    skipped,
	}, err
}

func (w WatchedConnection) proto() *pb.WatchedConnection {
	return &pb.WatchedConnection{Plugin: w.Plugin, Connection: w.Connection}
}

func watchedConnectionFrom(p *pb.WatchedConnection) WatchedConnection {
	return WatchedConnection{Plugin: p.GetPlugin(), Connection: p.GetConnection()}
}

func (r *Reset) proto() *pb.Resync {
	if r == nil {
		return nil
	}
	return &pb.Resync{Cause: string(r.Cause), Connections: each(r.Connections, WatchedConnection.proto)}
}

func resetFrom(p *pb.Resync) (*Reset, error) {
	if p == nil {
		return nil, nil //nolint:nilnil // No reset is a value: the delta holds changes.
	}
	cause, err := closed[ResetCause](p.GetCause(), "cause of a reset", false)
	return &Reset{Cause: cause, Connections: each(p.GetConnections(), watchedConnectionFrom)}, err
}

func (d Delta) proto() *pb.WatchDelta {
	return &pb.WatchDelta{
		Cursor:     d.Cursor,
		More:       d.More,
		Settled:    timestamp(d.Settled),
		Coverage:   d.Coverage.proto(),
		Truncation: d.Truncation.proto(),
		Nodes:      each(d.Nodes, NodeChange.proto),
		Edges:      each(d.Edges, EdgeChange.proto),
		Runs:       each(d.Runs, RunChange.proto),
		Resync:     d.Reset.proto(),
	}
}

func deltaFrom(p *pb.WatchDelta) (Delta, error) {
	if p.GetResync() != nil && len(p.GetNodes())+len(p.GetEdges())+len(p.GetRuns()) != 0 {
		return Delta{}, wireError("a reset cannot carry changes")
	}
	settled, err := instant(p.GetSettled(), "the settled instant")
	if err != nil {
		return Delta{}, err
	}
	coverage, err := coverageFrom(p.GetCoverage())
	if err != nil {
		return Delta{}, err
	}
	truncation, err := truncationFrom(p.GetTruncation())
	if err != nil {
		return Delta{}, err
	}
	nodes, err := eachFrom(p.GetNodes(), nodeChangeFrom)
	if err != nil {
		return Delta{}, err
	}
	edges, err := eachFrom(p.GetEdges(), edgeChangeFrom)
	if err != nil {
		return Delta{}, err
	}
	runs, err := eachFrom(p.GetRuns(), runChangeFrom)
	if err != nil {
		return Delta{}, err
	}
	reset, err := resetFrom(p.GetResync())
	return Delta{
		Cursor:     p.GetCursor(),
		More:       p.GetMore(),
		Settled:    settled,
		Coverage:   coverage,
		Truncation: truncation,
		Nodes:      nodes,
		Edges:      edges,
		Runs:       runs, Reset: reset,
	}, err
}
