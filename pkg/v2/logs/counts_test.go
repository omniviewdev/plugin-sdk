package logsv2

import (
	"reflect"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// A plugin whose catalog is paged by its provider may not know how many sources there are, how
// many are selected or how many wait. An absent count says so; a count that is zero says zero. A
// plain proto3 number cannot tell them apart, and a host that reads an absent count as 0 shows a
// catalog of "0 sources". Adding presence to a field later is compatible on the wire, but a reader
// of the old contract would already have taken the absence for zero.
func TestTheCountsAPluginMayNotKnowAreOptionalOnTheWire(t *testing.T) {
	file := logsv2pb.File_proto_v2_logs_logs_proto
	for message, fields := range map[protoreflect.Name][]protoreflect.Name{
		"SessionSummary":      {"total", "selected", "waiting", "pending", "failed"},
		"FacetValue":          {"count"},
		"ListSourcesResponse": {"total", "matching"},
	} {
		desc := file.Messages().ByName(message)
		for _, name := range fields {
			if field := desc.Fields().ByName(name); field == nil || !field.HasPresence() {
				t.Errorf("%s.%s tracks no presence: an absent count reads as zero", message, name)
			}
		}
	}
}

// An absent count crosses as absent and a zero count as zero, in the summary of a session, in a
// page of the catalog and in the values of a dimension.
func TestACountThatIsUnknownStaysUnknownAndAZeroCountStaysZero(t *testing.T) {
	unknown := Summary{Streaming: 2, Limit: 20, Ceiling: 100, Revision: 1}
	zero := Summary{
		Total: new(0), Selected: new(0), Waiting: new(0), Pending: new(0), Failed: new(0),
		Streaming: 2, Limit: 20, Ceiling: 100, Revision: 1,
	}
	for name, summary := range map[string]Summary{"unknown": unknown, "zero": zero} {
		got := summaryFromProto(summaryToProto(summary))
		if !reflect.DeepEqual(got, summary) {
			t.Errorf("%s counts came back as %s, want %s", name, describeCounts(got), describeCounts(summary))
		}
	}
	// One count may be known while the others are not.
	mixed := Summary{Total: new(7), Waiting: new(0)}
	if got := summaryFromProto(summaryToProto(mixed)); known(got.Total) != 7 || got.Selected != nil || got.Waiting == nil || *got.Waiting != 0 || got.Pending != nil {
		t.Errorf("mixed counts came back as %s", describeCounts(got))
	}

	page := &SourcePage{
		Facets: []Facet{{Key: "pod", Values: []FacetValue{{Value: "a"}, facetValue("b", 0), facetValue("c", 3)}}},
	}
	got := sourcePageFromProto(sourcePageToProto(page))
	if !reflect.DeepEqual(got.Facets, page.Facets) || got.Total != nil || got.Matching != nil {
		t.Errorf("a page of unknown counts came back as %s, total %v", describeFacetValues(got.Facets[0].Values), got.Total)
	}
	values := &FacetValuePage{Values: []FacetValue{{Value: "a"}, facetValue("b", 0)}}
	if back := facetValuesFromProto(facetValuesToProto(values)); !reflect.DeepEqual(back, values) {
		t.Errorf("values came back as %s", describeFacetValues(back.Values))
	}
}

// A plugin that sends a summary without counts, or no summary at all, is read as one that does not
// know them: a reader of the contract must not show "0 sources".
func TestASummaryWithoutCountsIsReadAsOneThatDoesNotKnowThem(t *testing.T) {
	for name, p := range map[string]*logsv2pb.SessionSummary{"without counts": {Limit: 20}, "missing": nil} {
		got := summaryFromProto(p)
		if got.Total != nil || got.Selected != nil || got.Waiting != nil || got.Pending != nil || got.Failed != nil {
			t.Errorf("a summary %s is read as %s", name, describeCounts(got))
		}
	}
}
