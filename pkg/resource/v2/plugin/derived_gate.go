package plugin

import (
	"slices"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A host that predates derived facts refuses a message carrying fields it does
// not know, so a plugin sends them only on calls that announce
// FeatureDerivedFacts. Everything else the host receives is unchanged.

// withoutDerivedFacts removes derived facts from an encoded response.
func withoutDerivedFacts(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.Facts, t.Links = nil, nil
	}
	if record := out.GetRecord(); record != nil {
		record.Derived = nil
	}
	for _, record := range out.GetPage().GetRecords() {
		record.Derived = nil
	}
}

// observationsWithoutDerived returns observations without derived facts. It
// copies only when one carries some and never rewrites the provider's slice.
func observationsWithoutDerived(observations []resourcev2.SourceObservation) []resourcev2.SourceObservation {
	for i := range observations {
		if observations[i].Derived == nil {
			continue
		}
		out := slices.Clone(observations)
		for j := i; j < len(out); j++ {
			out[j].Derived = nil
		}
		return out
	}
	return observations
}

// changesWithoutDerived is observationsWithoutDerived for the upserts of changes.
func changesWithoutDerived(changes []resourcev2.SourceChange) []resourcev2.SourceChange {
	var out []resourcev2.SourceChange
	for i := range changes {
		observation := changes[i].Observation
		if observation == nil || observation.Derived == nil {
			continue
		}
		if out == nil {
			out = slices.Clone(changes)
		}
		stripped := *observation
		stripped.Derived = nil
		out[i].Observation = &stripped
	}
	if out == nil {
		return changes
	}
	return out
}

// withoutDerivedAt drops observation i's derived facts, copying observations on
// the first drop (owned false) so the provider's slice is never rewritten.
func withoutDerivedAt(observations []resourcev2.SourceObservation, i int, owned bool) ([]resourcev2.SourceObservation, bool) {
	if !owned {
		observations = slices.Clone(observations)
	}
	observations[i].Derived = nil
	return observations, true
}

// changesCarryDerived reports whether an upsert in changes carries derived facts.
func changesCarryDerived(changes []resourcev2.SourceChange) bool {
	for i := range changes {
		if observation := changes[i].Observation; observation != nil && observation.Derived != nil {
			return true
		}
	}
	return false
}
