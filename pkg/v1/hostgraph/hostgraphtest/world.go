package hostgraphtest

import (
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
)

// Plugin is the id of the plugin of [Standard].
const Plugin = "acme"

// Connection is the id of the one connection of [Standard].
const Connection = "prod"

// Step is one commit of a [World]: the changes that take place at one instant, and the action runs that finished
// then.
type Step struct {
	Put    []Resource
	Link   []Link
	Remove []Ref
	Runs   []Run
}

// World is a graph told as the commits that made it, in order. The commit at position n is stamped
// [Epoch] + n * [Tick], so that a host that is not this package's can be given the same graph at the same instants.
type World struct {
	// Plugin is the plugin that serves the graph.
	Plugin string
	Steps  []Step
}

// Epoch is the instant of the first commit of a world.
func Epoch() time.Time { return time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC) }

// InstantOf is the instant of the commit at a position of a world.
func InstantOf(step int) time.Time { return Epoch().Add(time.Duration(step) * Tick) }

const (
	widgetType = "widgets"
	labelApp   = "app"
	appAlpha   = "alpha"
	appBeta    = "beta"
	incarnated = "inc-1"
	teeth      = 12
	sizeFirst  = 3
	sizeSecond = 5
	ready      = "ready"
	factStatus = "status"
	factSize   = "size"
	lastStep   = 2
)

// Standard is the graph of the golden cases: one plugin, one connection, five resources of three types and three
// relationships, over three commits.
//
//   - Commit 0: the widgets w1 and w2, the gadgets g1 and g2 and the sprocket s1 begin to exist. w1 owns g1 and g2, and
//     g1 uses s1.
//   - Commit 1: w1 changes its facts. An action targeting w1 and affecting g1 finishes.
//   - Commit 2: g2 is removed, and the relationship w1 owns g2 with it. A rollback on g1 names the earlier run.
func Standard() World {
	widgetOne := Ref{Connection: Connection, Type: widgetType, Name: "w1"}
	widgetTwo := Ref{Connection: Connection, Type: widgetType, Name: "w2"}
	gadgetOne := Ref{Connection: Connection, Type: "gadgets", Name: "g1"}
	gadgetTwo := Ref{Connection: Connection, Type: "gadgets", Name: "g2"}
	sprocket := Ref{Connection: Connection, Type: "sprockets", Name: "s1"}
	alpha := map[string]string{labelApp: appAlpha}
	return World{
		Plugin: Plugin,
		Steps: []Step{
			{
				Put: []Resource{
					{
						Ref: widgetOne, Labels: alpha, Incarnation: incarnated,
						Facts: map[string]any{factSize: sizeFirst, factStatus: ready},
					},
					{
						Ref: widgetTwo, Labels: map[string]string{labelApp: appBeta},
						Facts: map[string]any{factSize: 1, factStatus: ready},
					},
					{Ref: gadgetOne, Labels: alpha, Facts: map[string]any{"mode": "fast"}},
					{Ref: gadgetTwo, Labels: alpha, Facts: map[string]any{"mode": "slow"}},
					{Ref: sprocket, Facts: map[string]any{"teeth": teeth}},
				},
				Link: []Link{
					{From: widgetOne, To: gadgetOne, Relationship: "owns"},
					{From: widgetOne, To: gadgetTwo, Relationship: "owns"},
					{
						From: gadgetOne, To: sprocket, Relationship: "uses", Label: "drive",
					},
				},
			},
			{
				Put: []Resource{
					{
						Ref: widgetOne, Labels: alpha, Incarnation: incarnated,
						Facts: map[string]any{factSize: sizeSecond, factStatus: ready},
					},
				},
				Runs: []Run{{
					ID: "run-1", ActionID: "restart", Outcome: "succeeded", Target: widgetOne,
					Affected: []Ref{gadgetOne}, Finished: InstantOf(1),
				}},
			},
			{
				Remove: []Ref{gadgetTwo},
				Runs: []Run{{
					ID: "run-2", ActionID: "undo", Outcome: "succeeded", Target: gadgetOne, Finished: InstantOf(lastStep),
					Origin: &hostgraph.ActionOrigin{
						Kind: "rollback", CheckID: "health", CheckVersion: "1", FindingID: "slow", FixID: "restart", OfRun: "run-1",
					},
				}},
			},
		},
	}
}

// Load commits the steps of a world, in order. The host clock must be at [Epoch].
func (h *Host) Load(world World) {
	for _, step := range world.Steps {
		for _, resource := range step.Put {
			h.Put(resource)
		}
		for _, link := range step.Link {
			if err := h.Link(link); err != nil {
				panic("hostgraphtest: invalid world: " + err.Error())
			}
		}
		for _, ref := range step.Remove {
			h.Remove(ref)
		}
		h.Commit()
		for _, run := range step.Runs {
			h.RecordRun(run)
		}
	}
}
