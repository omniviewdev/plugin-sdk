package action

import commonpb "github.com/omniviewdev/plugin-sdk/proto/v1/common"

// TargetBuilder describes how to build a dynamic list of targets from resource data.
type TargetBuilder struct {
	Label         string            `json:"label"`
	LabelSelector string            `json:"label_selector"`
	Paths         []string          `json:"paths"`
	Selectors     map[string]string `json:"selectors"`
}

// ToProto converts the builder to its wire representation.
func (b TargetBuilder) ToProto() *commonpb.ActionTargetBuilder {
	return &commonpb.ActionTargetBuilder{
		Label:         b.Label,
		LabelSelector: b.LabelSelector,
		Paths:         b.Paths,
		Selectors:     b.Selectors,
	}
}

// TargetBuilderFromProto decodes a builder. A nil message yields the zero value.
func TargetBuilderFromProto(p *commonpb.ActionTargetBuilder) TargetBuilder {
	return TargetBuilder{
		Label:         p.GetLabel(),
		LabelSelector: p.GetLabelSelector(),
		Paths:         p.GetPaths(),
		Selectors:     p.GetSelectors(),
	}
}
