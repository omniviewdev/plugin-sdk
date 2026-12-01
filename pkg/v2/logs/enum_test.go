package logsv2

import (
	"strings"
	"testing"

	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// Every enum of the contract starts with a zero that says nothing: a message that leaves a field
// out, or an old reader of a new message, must never read the zero as a value.
func TestEveryEnumOfTheContractStartsWithAnUnspecifiedZero(t *testing.T) {
	enums := logsv2pb.File_proto_v2_logs_logs_proto.Enums()
	for i := range enums.Len() {
		enum := enums.Get(i)
		zero := enum.Values().ByNumber(0)
		if zero == nil || !strings.HasSuffix(string(zero.Name()), "_UNSPECIFIED") {
			t.Errorf("the zero of %s is %v, want an unspecified value", enum.Name(), zero)
		}
	}
}

// A number that the SDK does not know comes from a newer plugin. It stays as it came, so that a
// reader tells it from every value it knows: it is not read as one of them, and it is not lost.
func TestAnEnumNumberTheSDKDoesNotKnowStaysRaw(t *testing.T) {
	const unknown = 77
	for name, got := range map[string]int{
		"line origin":    int(lineOriginFromProto(unknown)),
		"level":          int(levelFromProto(unknown)),
		"source state":   int(sourceStateFromProto(unknown)),
		"waiting reason": int(waitingReasonFromProto(unknown)),
		"option kind":    int(optionKindFromProto(unknown)),
		"session status": int(sessionStatusFromProto(unknown)),
		"end cause":      int(endCauseFromProto(unknown)),
	} {
		if got != unknown {
			t.Errorf("a %s of %d is read as %d", name, unknown, got)
		}
	}
	// The same through the messages that carry them.
	out := streamOutputFromProto(&logsv2pb.StreamOutput{Payload: &logsv2pb.StreamOutput_Batch{
		Batch: &logsv2pb.LogLineBatch{Lines: []*logsv2pb.LogLine{{Origin: unknown, Level: unknown}}},
	}})
	if line := out.Batch.Lines[0]; int(line.Origin) != unknown || int(line.Level) != unknown {
		t.Errorf("a line with origin and level %d is read as origin %d and level %d", unknown, line.Origin, line.Level)
	}
}

// The zero of a Go type is not a value either: a line that was never given an origin is not a line
// of the current instance.
func TestTheZeroLineOriginIsNoneOfTheOnesTheSDKKnows(t *testing.T) {
	var zero LogLineOrigin
	for name, known := range map[string]LogLineOrigin{
		"current": LogLineOriginCurrent, "previous": LogLineOriginPrevious, "system": LogLineOriginSystem,
	} {
		if zero == known {
			t.Errorf("the zero origin is the %s origin", name)
		}
	}
}
