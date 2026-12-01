package logsv2

import (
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
