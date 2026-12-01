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

// The zero of the type is the unspecified origin, which the contract names.
func TestTheZeroLineOriginIsTheUnspecifiedOne(t *testing.T) {
	var line LogLine
	if line.Origin != LogLineOriginUnspecified || int32(LogLineOriginUnspecified) != int32(logsv2pb.LogLineOrigin_LOG_LINE_ORIGIN_UNSPECIFIED) {
		t.Fatalf("a line with no origin has origin %d", line.Origin)
	}
}

// A conversion between a Go enum and its proto enum is the number itself, so every constant must
// have the number of the proto's value, and a number that the SDK does not know must cross in
// either direction as it is.
func TestEveryEnumConstantHasTheNumberOfItsProtoValue(t *testing.T) {
	type pair struct {
		name      string
		got, want int32
	}
	var pairs []pair
	add := func(name string, got, want int32) { pairs = append(pairs, pair{name, got, want}) }
	for _, c := range []struct {
		g LogLineOrigin
		p logsv2pb.LogLineOrigin
	}{
		{LogLineOriginUnspecified, logsv2pb.LogLineOrigin_LOG_LINE_ORIGIN_UNSPECIFIED},
		{LogLineOriginCurrent, logsv2pb.LogLineOrigin_LOG_LINE_ORIGIN_CURRENT},
		{LogLineOriginPrevious, logsv2pb.LogLineOrigin_LOG_LINE_ORIGIN_PREVIOUS},
		{LogLineOriginSystem, logsv2pb.LogLineOrigin_LOG_LINE_ORIGIN_SYSTEM},
	} {
		add("line origin", int32(lineOriginToProto(c.g)), int32(c.p))
		add("line origin back", int32(lineOriginFromProto(c.p)), int32(c.g))
	}
	for _, c := range []struct {
		g LogLevel
		p logsv2pb.LogLevel
	}{
		{LogLevelUnspecified, logsv2pb.LogLevel_LOG_LEVEL_UNSPECIFIED},
		{LogLevelTrace, logsv2pb.LogLevel_LOG_LEVEL_TRACE},
		{LogLevelDebug, logsv2pb.LogLevel_LOG_LEVEL_DEBUG},
		{LogLevelInfo, logsv2pb.LogLevel_LOG_LEVEL_INFO},
		{LogLevelWarn, logsv2pb.LogLevel_LOG_LEVEL_WARN},
		{LogLevelError, logsv2pb.LogLevel_LOG_LEVEL_ERROR},
		{LogLevelFatal, logsv2pb.LogLevel_LOG_LEVEL_FATAL},
	} {
		add("level", int32(levelToProto(c.g)), int32(c.p))
		add("level back", int32(levelFromProto(c.p)), int32(c.g))
	}
	for _, c := range []struct {
		g SourceState
		p logsv2pb.SourceState
	}{
		{StateAvailable, logsv2pb.SourceState_SOURCE_STATE_AVAILABLE},
		{StateWaiting, logsv2pb.SourceState_SOURCE_STATE_WAITING},
		{StatePending, logsv2pb.SourceState_SOURCE_STATE_PENDING},
		{StateConnecting, logsv2pb.SourceState_SOURCE_STATE_CONNECTING},
		{StateStreaming, logsv2pb.SourceState_SOURCE_STATE_STREAMING},
		{StateReconnecting, logsv2pb.SourceState_SOURCE_STATE_RECONNECTING},
		{StateEnded, logsv2pb.SourceState_SOURCE_STATE_ENDED},
		{StateFailed, logsv2pb.SourceState_SOURCE_STATE_FAILED},
		{StateRemoved, logsv2pb.SourceState_SOURCE_STATE_REMOVED},
	} {
		add("source state", int32(sourceStateToProto(c.g)), int32(c.p))
		add("source state back", int32(sourceStateFromProto(c.p)), int32(c.g))
	}
	for _, c := range []struct {
		g WaitingReason
		p logsv2pb.WaitingReason
	}{
		{WaitingNone, logsv2pb.WaitingReason_WAITING_REASON_UNSPECIFIED},
		{WaitingLimit, logsv2pb.WaitingReason_WAITING_REASON_LIMIT},
		{WaitingBreaker, logsv2pb.WaitingReason_WAITING_REASON_BREAKER},
	} {
		add("waiting reason", int32(waitingReasonToProto(c.g)), int32(c.p))
		add("waiting reason back", int32(waitingReasonFromProto(c.p)), int32(c.g))
	}
	for _, c := range []struct {
		g OptionKind
		p logsv2pb.LogOptionKind
	}{
		{OptionSince, logsv2pb.LogOptionKind_LOG_OPTION_KIND_SINCE},
		{OptionPrevious, logsv2pb.LogOptionKind_LOG_OPTION_KIND_PREVIOUS},
		{OptionTail, logsv2pb.LogOptionKind_LOG_OPTION_KIND_TAIL},
	} {
		add("option kind", int32(optionKindToProto(c.g)), int32(c.p))
		add("option kind back", int32(optionKindFromProto(c.p)), int32(c.g))
	}
	for _, c := range []struct {
		g SessionStatus
		p logsv2pb.SessionStatus
	}{
		{SessionInitializing, logsv2pb.SessionStatus_SESSION_STATUS_INITIALIZING},
		{SessionActive, logsv2pb.SessionStatus_SESSION_STATUS_ACTIVE},
		{SessionEnded, logsv2pb.SessionStatus_SESSION_STATUS_ENDED},
	} {
		add("session status", int32(sessionStatusToProto(c.g)), int32(c.p))
		add("session status back", int32(sessionStatusFromProto(c.p)), int32(c.g))
	}
	for _, c := range []struct {
		g EndCause
		p logsv2pb.SessionEndCause
	}{
		{EndClosed, logsv2pb.SessionEndCause_SESSION_END_CAUSE_CLOSED},
		{EndCompleted, logsv2pb.SessionEndCause_SESSION_END_CAUSE_COMPLETED},
		{EndPluginStopped, logsv2pb.SessionEndCause_SESSION_END_CAUSE_PLUGIN_STOPPED},
		{EndConnectionLost, logsv2pb.SessionEndCause_SESSION_END_CAUSE_CONNECTION_LOST},
		{EndFailed, logsv2pb.SessionEndCause_SESSION_END_CAUSE_FAILED},
	} {
		add("end cause", int32(endCauseToProto(c.g)), int32(c.p))
		add("end cause back", int32(endCauseFromProto(c.p)), int32(c.g))
	}
	add("stream command", int32(streamInputToProto(StreamInput{Command: StreamCommandClose}).Command),
		int32(logsv2pb.StreamCommand_STREAM_COMMAND_CLOSE))
	add("stream command back", int32(streamInputFromProto(&logsv2pb.StreamInput{
		Command: logsv2pb.StreamCommand_STREAM_COMMAND_CLOSE,
	}).Command), int32(StreamCommandClose))
	for _, p := range pairs {
		if p.got != p.want {
			t.Errorf("%s: %d, want %d", p.name, p.got, p.want)
		}
	}

	// A number that the SDK does not know crosses as it is.
	const unknown = 77
	if got := int32(lineOriginToProto(unknown)); got != unknown {
		t.Errorf("an unknown line origin is sent as %d", got)
	}
	if got := int32(streamInputFromProto(&logsv2pb.StreamInput{Command: unknown}).Command); got != unknown {
		t.Errorf("an unknown command is read as %d", got)
	}
}
