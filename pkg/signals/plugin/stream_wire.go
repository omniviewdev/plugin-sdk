package signalsplugin

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// What both ends of the stream hold to. The stream is one for every session of a plugin, and every list on either end
// of it is bounded by a number below or by the credit of a session: no queue here grows with what a peer sends.
const (
	// maxStreamSessions is the most sessions that one stream carries at once. The host never has more: a session holds
	// one of its client's places until its sink has had the last of it, whichever stream it was on. A host that asks for
	// another has its session refused.
	maxStreamSessions = 256
	// maxServerStreams is the most streams that a plugin serves at once: the host's one stream, and the one that it
	// opens again while the first is ending.
	maxServerStreams = 2
	// maxLateAnswers is the most answers that a stream waits for to calls of sessions that the plugin has ended: one
	// for each place of the client. A plugin that leaves more unanswered has its stream retired.
	maxLateAnswers = maxStreamSessions
	// maxSessionCalls is the most calls that one session has in flight: an update, a page of sources, a page of the
	// values of a facet. A host that makes another has it refused.
	maxSessionCalls = 8
	// maxQueuedReports is the most reports of one session that a host holds for a consumer that has not taken them. A
	// plugin that sends more is ended: reports are not held up by credit, so this is the bound of what they hold.
	maxQueuedReports = 1024
	// minFrameCredit is the least that a frame costs in credit, so that the frames that a session holds are at most a
	// few thousand, whatever their size on the wire.
	minFrameCredit = 256
)

// frameCredit returns what a frame of wire bytes on the wire costs in the credit of its session. The plugin charges it
// when it sends the frame and the host when it takes it, from the same number, the bytes of the message.
func frameCredit(wire int) int { return max(wire, minFrameCredit) }

// The sentences that a session or a stream ends with. They are the SDK's, and no byte of what a peer sent is in one:
// a peer that breaks the protocol is told that it did, and not how, in words that it chose.
const (
	sentenceProtocol = "the plugin broke the protocol of the signals stream"
	sentenceCredit   = "the plugin sent more than the host had credit for"
	sentenceLost     = "the stream to the plugin ended"
	sentenceReport   = "the plugin sent more reports than the host takes"
	sentenceSequence = "the plugin sent a frame out of the order of its session"
	sentenceConsumer = "the host stopped taking what the session sent"
	sentenceFrame    = "the plugin sent a frame that breaks the contract"
	sentenceEvent    = "the plugin sent a report that breaks the contract"
	sentenceReply    = "the plugin answered a call that the host did not make"
	sentenceHost     = "the host broke the protocol of the signals stream"
	sentenceLate     = "the plugin left more calls unanswered than the host waits for"
)

// violation is the error that ends a stream, or a session, for a peer that broke the protocol. It is a sentence of
// this package, and never holds a byte that the peer sent.
type violation string

func (v violation) Error() string { return string(v) }

// refuse returns the sentence for a rule that a frame or a report broke: the rule is one word of this package.
func ruleSentence(lead string, err error) string {
	if refused, ok := err.(*signals.Error); ok { //nolint:errorlint // Only the error of the check itself names a rule.
		return lead + " (rule " + string(refused.Rule) + ")"
	}
	return lead
}

// failureOf returns the failure that a session or a call is refused with: the code of the kind of the error, and no
// text.
func failureOf(err error) *signalspb.Failure {
	return failure(codeOf(signals.ProviderErrorKindOf(err)))
}

// statusOf returns the error that a host's call returns for a failure that a plugin sent: the code that it said, when
// it is a code of a failure, and the sentence of the SDK for it. A code that is not a gRPC code of a failure is the
// plugin's own failure.
func statusOf(f *signalspb.Failure) error {
	code := codes.Internal
	if n := f.GetCode(); n > 0 && n <= int32(codes.Unauthenticated) {
		code = codes.Code(n)
	}
	return status.Error(code, kindOf(code).Sentence())
}
