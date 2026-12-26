package networker

import (
	"context"

	networkerpb "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
)

// Reason says why a session looks for its tunnel again, why it failed, or why one was refused
// its start. It is a code and never words of the plugin: what a login or a tunnel says can
// hold a sign-in code, a credential or an address, and no filter finds every one. A reader
// has words of its own for each. The set is closed for a plugin and open for a reader: a
// later release may add one, and a reader takes a code that it does not know as
// ReasonUnspecified.
type Reason string

const (
	// ReasonUnspecified says nothing of the cause.
	ReasonUnspecified Reason = ""
	// ReasonTargetDeleted means that what was forwarded to does not exist any more.
	ReasonTargetDeleted Reason = "TARGET_DELETED"
	// ReasonTargetFinished means that it ran to its end.
	ReasonTargetFinished Reason = "TARGET_FINISHED"
	// ReasonTargetNotRunning means that it exists and nothing of it runs.
	ReasonTargetNotRunning Reason = "TARGET_NOT_RUNNING"
	// ReasonTargetScaledToZero means that it exists and is set to run nothing: a person
	// scales it up.
	ReasonTargetScaledToZero Reason = "TARGET_SCALED_TO_ZERO"
	// ReasonTargetStarting means that it does not run yet: a session that reconnects waits
	// for it, and a start can be made in a while.
	ReasonTargetStarting Reason = "TARGET_STARTING"
	// ReasonPortRemoved means that it does not serve the forwarded port any more.
	ReasonPortRemoved Reason = "PORT_REMOVED"
	// ReasonLoginFailed means that the login of the connection was refused: a person
	// logs in again.
	ReasonLoginFailed Reason = "LOGIN_FAILED"
	// ReasonLoginPending means that a login that a person may have to give, as in a browser,
	// is awaited. A session that FAILED never says it.
	ReasonLoginPending Reason = "LOGIN_PENDING"
	// ReasonAccessDenied means that the login is good and may not forward: another
	// login does not help, a right does.
	ReasonAccessDenied Reason = "ACCESS_DENIED"
	// ReasonUnreachable means that the system behind the connection does not answer.
	ReasonUnreachable Reason = "UNREACHABLE"
	// ReasonTunnelLost means that the tunnel broke.
	ReasonTunnelLost Reason = "TUNNEL_LOST"
)

// ForwarderUpdate is how the tunnel of a started session stands now. Each one
// replaces the one before it.
type ForwarderUpdate struct {
	// Reason is why, if the forwarder says so.
	Reason Reason
	// Reconnecting means that nothing is forwarded while the forwarder looks for
	// its tunnel again.
	Reconnecting bool
}

// EndError is a fatal error of a forwarder that says why. The session that it ends carries
// the Reason alone. Before ForwarderResult.Ready, or as the error of the forwarder itself, it
// refuses the start, and PluginClient returns an EndError with that Reason in turn.
//
// Err never leaves the plugin but for its class. The manager logs the type and the class of
// it: a forwarder that wants its text in a log takes out what is secret and writes it itself.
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
	return string(e.Reason)
}

// Unwrap returns Err.
func (e *EndError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

//nolint:gochecknoglobals // Read-only table.
var reasons = map[Reason]networkerpb.PortForwardReason{
	ReasonUnspecified:        networkerpb.PortForwardReason_PORT_FORWARD_REASON_UNSPECIFIED,
	ReasonTargetDeleted:      networkerpb.PortForwardReason_PORT_FORWARD_REASON_TARGET_DELETED,
	ReasonTargetFinished:     networkerpb.PortForwardReason_PORT_FORWARD_REASON_TARGET_FINISHED,
	ReasonTargetNotRunning:   networkerpb.PortForwardReason_PORT_FORWARD_REASON_TARGET_NOT_RUNNING,
	ReasonTargetScaledToZero: networkerpb.PortForwardReason_PORT_FORWARD_REASON_TARGET_SCALED_TO_ZERO,
	ReasonTargetStarting:     networkerpb.PortForwardReason_PORT_FORWARD_REASON_TARGET_STARTING,
	ReasonPortRemoved:        networkerpb.PortForwardReason_PORT_FORWARD_REASON_PORT_REMOVED,
	ReasonLoginFailed:        networkerpb.PortForwardReason_PORT_FORWARD_REASON_LOGIN_FAILED,
	ReasonLoginPending:       networkerpb.PortForwardReason_PORT_FORWARD_REASON_LOGIN_PENDING,
	ReasonAccessDenied:       networkerpb.PortForwardReason_PORT_FORWARD_REASON_ACCESS_DENIED,
	ReasonUnreachable:        networkerpb.PortForwardReason_PORT_FORWARD_REASON_UNREACHABLE,
	ReasonTunnelLost:         networkerpb.PortForwardReason_PORT_FORWARD_REASON_TUNNEL_LOST,
}

func reasonFromProto(p networkerpb.PortForwardReason) Reason {
	for reason, wire := range reasons {
		if wire == p {
			return reason
		}
	}
	return ReasonUnspecified
}

// warnUnknown says that a forwarder stated something that is no reason. What it was is never
// logged: a plugin that put the words of its login there must not find them there.
func (m *Manager) warnUnknown(ctx context.Context, sessionID string, reason Reason) {
	if _, known := reasons[reason]; !known {
		m.log.Warnw(ctx, "port forwarder stated a reason that does not exist; the session states none",
			"session_id", sessionID)
	}
}

// standing is how a session of this state may say that it stands, whoever says it: the
// manager, the provider of a plugin, or an answer that a client reads. It looks for its
// tunnel only while it is active. It has a reason only while it does, or when it failed,
// and what is awaited (a login, a start) is no reason of an end.
func standing(state SessionState, reconnecting bool, reason Reason) (bool, Reason) {
	reconnecting = reconnecting && state == SessionStateActive
	_, known := reasons[reason]
	awaited := reason == ReasonLoginPending || reason == ReasonTargetStarting
	if !known || !reconnecting && (state != SessionStateFailed || awaited) {
		reason = ReasonUnspecified
	}
	return reconnecting, reason
}
