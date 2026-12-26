package networker

import (
	"context"
	"unicode"
	"unicode/utf8"

	networkerpb "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
)

// maxReasonTextBytes bounds the text of a reason: a few words beside a row.
const maxReasonTextBytes = 80

// ReasonCode is the class of a Reason. The set is closed for a plugin and open for
// a reader: a later release may add one, and a reader takes a code that it does not
// know as ReasonUnspecified and still shows the text.
type ReasonCode string

const (
	// ReasonUnspecified says nothing of the cause.
	ReasonUnspecified ReasonCode = ""
	// ReasonTargetDeleted means that what was forwarded to does not exist any more.
	ReasonTargetDeleted ReasonCode = "TARGET_DELETED"
	// ReasonTargetFinished means that it ran to its end.
	ReasonTargetFinished ReasonCode = "TARGET_FINISHED"
	// ReasonTargetNotRunning means that it exists and nothing of it runs.
	ReasonTargetNotRunning ReasonCode = "TARGET_NOT_RUNNING"
	// ReasonPortRemoved means that it does not serve the forwarded port any more.
	ReasonPortRemoved ReasonCode = "PORT_REMOVED"
	// ReasonLoginFailed means that the login of the connection was refused: a person
	// logs in again.
	ReasonLoginFailed ReasonCode = "LOGIN_FAILED"
	// ReasonLoginPending means that a session that reconnects waits for a login that a
	// person may have to give, as in a browser. A session that FAILED never says it.
	ReasonLoginPending ReasonCode = "LOGIN_PENDING"
	// ReasonAccessDenied means that the login is good and may not forward: another
	// login does not help, a right does.
	ReasonAccessDenied ReasonCode = "ACCESS_DENIED"
	// ReasonUnreachable means that the system behind the connection does not answer.
	ReasonUnreachable ReasonCode = "UNREACHABLE"
	// ReasonTunnelLost means that the tunnel broke.
	ReasonTunnelLost ReasonCode = "TUNNEL_LOST"
)

// Reason says why a session looks for its tunnel again, or why it failed.
//
// Text is the plugin's own few words for a person ("Workload deleted"). It is
// never the text of an error, and holds no address and no credential. One that is
// longer than 80 bytes, is not UTF-8 or has a character that does not print is
// dropped by the manager, and by PluginClient too. A reader shows it as the
// plugin's words, and never as the host's.
type Reason struct {
	Code ReasonCode `json:"code,omitempty"`
	Text string     `json:"text,omitempty"`
}

// ForwarderUpdate is how the tunnel of a started session stands now. Each one
// replaces the one before it.
type ForwarderUpdate struct {
	// Reconnecting means that nothing is forwarded while the forwarder looks for
	// its tunnel again.
	Reconnecting bool
	// Reason is why, if the forwarder says so.
	Reason Reason
}

// EndError is a fatal error of a forwarder that says why the session ends. The
// session carries the Reason alone; Err goes to the log. It is for a session that
// started: before ForwarderResult.Ready it fails the start, whose answer has no reason.
type EndError struct {
	Reason Reason
	Err    error
}

// Error is the text of Err, or that of the Reason without one.
func (e *EndError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Reason.Text
}

// Unwrap returns Err.
func (e *EndError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

//nolint:gochecknoglobals // Read-only table.
var reasonCodes = map[ReasonCode]networkerpb.PortForwardReason_Code{
	ReasonUnspecified:      networkerpb.PortForwardReason_CODE_UNSPECIFIED,
	ReasonTargetDeleted:    networkerpb.PortForwardReason_CODE_TARGET_DELETED,
	ReasonTargetFinished:   networkerpb.PortForwardReason_CODE_TARGET_FINISHED,
	ReasonTargetNotRunning: networkerpb.PortForwardReason_CODE_TARGET_NOT_RUNNING,
	ReasonPortRemoved:      networkerpb.PortForwardReason_CODE_PORT_REMOVED,
	ReasonLoginFailed:      networkerpb.PortForwardReason_CODE_LOGIN_FAILED,
	ReasonLoginPending:     networkerpb.PortForwardReason_CODE_LOGIN_PENDING,
	ReasonAccessDenied:     networkerpb.PortForwardReason_CODE_ACCESS_DENIED,
	ReasonUnreachable:      networkerpb.PortForwardReason_CODE_UNREACHABLE,
	ReasonTunnelLost:       networkerpb.PortForwardReason_CODE_TUNNEL_LOST,
}

// toProto encodes the reason, or nothing for one that says nothing.
func (r Reason) toProto() *networkerpb.PortForwardReason {
	if r == (Reason{}) {
		return nil
	}
	return &networkerpb.PortForwardReason{Code: reasonCodes[r.Code], Text: r.Text}
}

func reasonFromProto(p *networkerpb.PortForwardReason) Reason {
	var reason Reason
	if text := p.GetText(); reasonTextFault(text) == "" {
		reason.Text = text
	}
	for code, wire := range reasonCodes {
		if wire == p.GetCode() {
			reason.Code = code
		}
	}
	return reason
}

// reasonTextFault says why text cannot be stated, or is "" when it can. One that
// reached the protobuf encoder without being UTF-8 would make the plugin's Get and
// List fail for as long as the session lives.
func reasonTextFault(text string) string {
	switch {
	case len(text) > maxReasonTextBytes:
		return "too-long"
	case !utf8.ValidString(text):
		return "not-utf8"
	}
	for _, r := range text {
		if !unicode.IsPrint(r) {
			return "not-printable"
		}
	}
	return ""
}

// statedReason is the reason as the session carries it. What was dropped is never
// logged: a forwarder that stated a credential by mistake must not find it there.
func (m *Manager) statedReason(ctx context.Context, sessionID string, reason Reason) Reason {
	if _, known := reasonCodes[reason.Code]; !known {
		m.log.Warnw(ctx, "port forwarder stated a reason code that does not exist; the session states none",
			"session_id", sessionID)
		reason.Code = ReasonUnspecified
	}
	if fault := reasonTextFault(reason.Text); fault != "" {
		m.log.Warnw(ctx, "port forwarder stated a reason text that cannot be stated; the session states none",
			"session_id", sessionID, "reason_text_class", fault, "reason_text_length", len(reason.Text))
		reason.Text = ""
	}
	return reason
}
