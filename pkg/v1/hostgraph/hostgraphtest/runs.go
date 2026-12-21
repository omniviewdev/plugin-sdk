package hostgraphtest

import (
	"context"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
)

const maxRunLinks = 32

func (h *Host) runLinks(run *recordedRun, selects scope, cut **hostgraph.Truncation) []hostgraph.RunLink {
	var links []hostgraph.RunLink
	for i, id := range run.refs {
		if !selects(id.ref) {
			continue
		}
		if len(links) == maxRunLinks {
			*cut = &hostgraph.Truncation{Truncated: true, Causes: []hostgraph.Cause{hostgraph.CauseRows}}
			break
		}
		link := hostgraph.RunLink{Resource: h.resourceOf(id), Role: roleTarget}
		if i != 0 || !run.hasTarget {
			link.Role, link.Disposition = roleAffected, dispositionAccepted
		}
		links = append(links, link)
	}
	return links
}

func (h *Host) addRun(answer *hostgraph.Changes, run *recordedRun, selects scope) {
	links := h.runLinks(run, selects, &answer.RunTruncation)
	if len(links) == 0 {
		return
	}
	action := &run.action
	answer.Runs = append(answer.Runs, hostgraph.ChangeRun{At: action.Finished, RunChange: hostgraph.RunChange{
		RunID: action.RunID, ActionID: action.ActionID, ActorKind: action.ActorKind,
		Started: action.Started, Finished: action.Finished, Outcome: action.Outcome, Links: links,
	}})
}

type runSelection struct {
	exact   *object
	selects scope
}

func (s runSelection) includes(id object) bool {
	if s.exact != nil {
		return s.exact.incarnation == id.incarnation && s.exact.ref.key() == id.ref.key()
	}
	return s.selects(id.ref)
}

func (h *Host) runSelection(request *hostgraph.ActionRunsRequest) (runSelection, error) {
	if request.Target.Reference != nil || request.Target.Handle != "" {
		id, err := h.resolve(request.Target)
		if err != nil {
			return runSelection{}, err
		}
		if id.incarnation == "" {
			return runSelection{}, invalidRequest("The runs of a resource need its incarnation.")
		}
		if !h.recorded(id.ref) {
			return runSelection{}, notFound()
		}
		return runSelection{exact: &id}, nil
	}
	if err := h.connection(request.Target.PluginID, request.Target.Connection); err != nil {
		return runSelection{}, err
	}
	return runSelection{selects: func(ref Ref) bool {
		if ref.Connection != request.Target.Connection || !h.recorded(ref) {
			return false
		}
		return len(request.Units) == 0 || slices.ContainsFunc(request.Units, func(unit hostgraph.Unit) bool {
			return unit.Type == ref.Type && scopeMatches(unit.Scope, ref.Scope)
		})
	}}, nil
}

// A rollback target needs its own admission, independent of the requested window and page.
func (h *Host) admittedOrigin(action *hostgraph.ActionRun, selected runSelection) *hostgraph.ActionOrigin {
	if action.Origin == nil {
		return nil
	}
	origin := *action.Origin
	if origin.OfRun != "" {
		for _, earlier := range h.runs {
			if earlier.action.RunID == action.RunID {
				break
			}
			if earlier.action.RunID == origin.OfRun && slices.ContainsFunc(earlier.refs, selected.includes) {
				return &origin
			}
		}
		origin.OfRun = ""
	}
	return &origin
}

func (s runSelection) inWindow(run *recordedRun, request *hostgraph.ActionRunsRequest) bool {
	finished := run.action.Finished
	if s.exact != nil {
		return !finished.Before(request.From) && (request.To.IsZero() || finished.Before(request.To))
	}
	return finished.After(request.From) && (request.To.IsZero() || !finished.After(request.To))
}

// ActionRuns implements [hostgraph.Service].
func (h *Host) ActionRuns(_ context.Context, request hostgraph.ActionRunsRequest) (hostgraph.ActionRunsResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	selected, err := h.runSelection(&request)
	if err != nil {
		return hostgraph.ActionRunsResult{}, err
	}
	var matched []*recordedRun
	for _, run := range h.runs {
		if selected.inWindow(run, &request) && slices.ContainsFunc(run.refs, selected.includes) {
			matched = append(matched, run)
		}
	}
	if selected.exact != nil {
		slices.SortStableFunc(matched, func(a, b *recordedRun) int { return b.action.Finished.Compare(a.action.Finished) })
	}
	list, next, err := paged(matched, request.Limit, hostgraph.MaxActionRuns, hostgraph.DefaultActionRuns, request.Cursor)
	if err != nil {
		return hostgraph.ActionRunsResult{}, err
	}
	answer := hostgraph.ActionRunsResult{Next: next}
	for _, held := range list {
		run := held.action
		run.Origin = h.admittedOrigin(&run, selected)
		switch {
		case selected.exact == nil:
			run.Links = h.runLinks(held, selected.selects, &answer.Truncation)
		case !held.hasTarget || slices.ContainsFunc(held.refs[1:], selected.includes):
			run.Role, run.Disposition = roleAffected, dispositionAccepted
		default:
			run.Role = roleTarget
		}
		answer.Runs = append(answer.Runs, run)
	}
	return answer, nil
}
