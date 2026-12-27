package resourcev2

import "slices"

// ActivityPresentation is safe, data-only presentation independent of business output.
type ActivityPresentation struct {
	Title    string            `json:"title"`
	Message  string            `json:"message,omitempty"`
	Details  string            `json:"details,omitempty"`
	Progress *ActivityProgress `json:"progress,omitempty"`
	Metrics  []ActivityMetric  `json:"metrics,omitempty"`
	Actions  []ActivityAction  `json:"actions,omitempty"`
	// Run is the work in detail, for a host that announced FeatureActivityRun. Any other is sent the rest.
	Run *ActivityRun `budget:"free-when-absent" json:"run,omitempty"`
}

type ActivityProgress struct {
	Kind    string `json:"kind"`
	Message string `json:"message,omitempty"`
	Current string `json:"current,omitempty"`
	Total   string `json:"total,omitempty"`
	Unit    string `json:"unit,omitempty"`
	Label   string `json:"label,omitempty"`
}

type ActivityMetric struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
	Unit  string `json:"unit,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

type ResourceNavigationIntent struct {
	PluginID       string            `json:"pluginID"`
	TargetID       string            `json:"targetId"`
	Route          AccessRoute       `json:"route"`
	Reference      ResourceReference `json:"reference"`
	Representation string            `json:"representation"`
}

type ResourceActionIntent struct {
	PluginID string        `json:"pluginID"`
	Request  ActionRequest `json:"request"`
}

// WithoutFormHints is the presentation as a plugin sends it: the descriptor each resource-action intent pins carries no
// form hints, and does not say that an action is for agents alone or what takes it back. Nothing tells these paths what
// the host reads, and a
// host from before one of them refuses the whole report or event for it. The host holds the declaration, and a pin
// without them matches it. p is left as it was.
func (p ActivityPresentation) WithoutFormHints() ActivityPresentation {
	copied := false
	for i := range p.Actions {
		intent := p.Actions[i].Intent
		if intent == nil || intent.Request.ExpectedDescriptor == nil {
			continue
		}
		if !copied {
			p.Actions, copied = slices.Clone(p.Actions), true
		}
		sent := *intent
		pinned := intent.Request.ExpectedDescriptor.WithoutFormHints().WithoutFormPaths().
			WithoutAgentOnly().WithoutReversedBy()
		sent.Request.ExpectedDescriptor = &pinned
		p.Actions[i].Intent = &sent
	}
	return p
}

type ActivityAction struct {
	ID     string                    `json:"id"`
	Kind   string                    `json:"kind"`
	Label  string                    `json:"label"`
	Target *ResourceNavigationIntent `json:"target,omitempty"`
	Intent *ResourceActionIntent     `json:"intent,omitempty"`
	TaskID string                    `json:"taskId,omitempty"`
}
