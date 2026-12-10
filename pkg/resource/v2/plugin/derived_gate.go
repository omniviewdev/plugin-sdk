package plugin

import (
	"context"
	"slices"

	"google.golang.org/protobuf/proto"

	logging "github.com/omniviewdev/plugin-sdk/log"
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
	if record := finiteResultRecord(out); record != nil {
		record.Derived = nil
	}
	for _, record := range out.GetPage().GetRecords() {
		record.Derived = nil
	}
}

func finiteResultRecord(out *resourcepb.Response) *resourcepb.Record {
	if apply := out.GetApply(); apply != nil {
		return apply.GetRecord()
	}
	return out.GetRecord()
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

// fitDerivedFacts drops the records' derived facts from a response the wire
// would refuse with them, over its byte, node or field limits: derived facts
// never fail the response carrying them. A response too small to pass the node
// limit (every node takes at least two bytes) is not walked.
func fitDerivedFacts(ctx context.Context, out *resourcepb.Response) {
	records := out.GetPage().GetRecords()
	if record := finiteResultRecord(out); record != nil {
		records = []*resourcepb.Record{record}
	}
	if !slices.ContainsFunc(records, func(record *resourcepb.Record) bool { return record.GetDerived() != nil }) {
		return
	}
	size := proto.Size(out)
	if size <= MaxWireBytes && 1+size/2 <= MaxNodes {
		return
	}
	if size <= MaxWireBytes {
		if nodes, fields := protoWireCost(out.ProtoReflect()); nodes <= MaxNodes && fields <= MaxFields {
			return
		}
	}
	for _, record := range records {
		record.Derived = nil
	}
	logging.Default().Warnw(ctx, "provider derived facts dropped", "error_code", "RESOURCE_LIMIT", "reason", "response exceeds wire limits", "records", len(records))
}

// admitDerived drops observations' derived facts that fail the session type's
// declared facts, link relations or bounds, as the SDK Controller does for its
// own: derived facts never fail a source. It copies observations on the first
// drop and reports whether it did.
func (e *sourceEmitter) admitDerived(ctx context.Context, observations []resourcev2.SourceObservation) ([]resourcev2.SourceObservation, bool) {
	owned := false
	for i := range observations {
		derived := observations[i].Derived
		if derived == nil {
			continue
		}
		if err := resourcev2.ValidateDerivedFacts(e.descriptor, *derived); err != nil {
			e.logDerivedDrop(ctx, err)
			observations, owned = withoutDerivedAt(observations, i, owned)
		}
	}
	return observations, owned
}

// admitChangesDerived is admitDerived for the upserts of changes.
func (e *sourceEmitter) admitChangesDerived(ctx context.Context, changes []resourcev2.SourceChange) ([]resourcev2.SourceChange, bool) {
	var out []resourcev2.SourceChange
	for i := range changes {
		observation := changes[i].Observation
		if observation == nil || observation.Derived == nil {
			continue
		}
		err := resourcev2.ValidateDerivedFacts(e.descriptor, *observation.Derived)
		if err == nil {
			continue
		}
		e.logDerivedDrop(ctx, err)
		if out == nil {
			out = slices.Clone(changes)
		}
		stripped := *observation
		stripped.Derived = nil
		out[i].Observation = &stripped
	}
	if out == nil {
		return changes, false
	}
	return out, true
}
