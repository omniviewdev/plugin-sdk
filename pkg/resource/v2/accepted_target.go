package resourcev2

import (
	"context"
	"errors"
)

// replacedError is the token that a RESET_REQUIRED carries. It says itself in no text, so that no log has it.
type replacedError struct{ found string }

func (*replacedError) Error() string { return "the connection reaches another system" }

// NewReplaced is the RESET_REQUIRED of a start or a check that found another system behind a connection than the one it
// reached before. found is the name of that system: the text that types.Connection.Target would hold for it, under the
// rules of a Target. When a person has answered that the connection may go there, the start that follows carries that
// name (AcceptedTarget).
//
// It is always a digest: the names of clusters and accounts can be longer than types.MaxConnectionTargetBytes or hold
// more than ASCII, and are nothing that a host may keep. A name that is empty or breaks the rules makes the error
// INTERNAL: nothing is followed, and nobody is asked about a system that has no name.
func NewReplaced(found string) error {
	if found == "" || validateConnectionTarget(found) != nil {
		return NewError(errorCodeInternal, "The system that was found has no valid name. Use a digest.")
	}
	return &ResourceOperationError{
		Code: errorCodeResetRequired, Message: "The connection reaches another system.", Err: &replacedError{found: found},
	}
}

// FoundTarget is the token of what a start or a check found, and empty for any other error.
func FoundTarget(err error) string {
	var replaced *replacedError
	if errors.As(err, &replaced) {
		return replaced.found
	}
	return ""
}

type acceptedTargetKey struct{}

// WithAcceptedTarget is the context of a start that a person has answered for: accepted is the one name that the
// question was about, whether NewReplaced gave it or the plugin listed it as a Target. The host sets it on the starts
// after the answer until one succeeds, and on no other. It need not stop the connection first: the Controller retires a
// client that was made without this answer before it makes the new one. What a stop does not end stays the host's to
// close before such a start, or it lives on at the old system: the connection's exec sessions, its port forwards that
// name no resource, and its log sessions.
func WithAcceptedTarget(ctx context.Context, accepted string) context.Context {
	return context.WithValue(ctx, acceptedTargetKey{}, accepted)
}

// AcceptedTarget answers what a person has accepted, in the context that CreateClient, OnStart and CheckConnection get:
// the name of the system that they answered for, empty where nobody did. The second result says that the host reads the
// name in NewReplaced and hands on the answer: a host from before that says false, and never carries one.
func AcceptedTarget(ctx context.Context) (string, bool) {
	accepted, asks := ctx.Value(acceptedTargetKey{}).(string)
	return accepted, asks
}
