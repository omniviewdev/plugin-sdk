package signalsplugin

import (
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// What reaches the host from a failure is a gRPC code and a sentence of this SDK, and never a word that a provider
// wrote. The hub reads the code (ProviderClassOf) and shows no text of the provider's, so a token, a path or a hostile
// string in a provider's error stays with the provider. The sentence of a refusal of the SDK itself may name the rule
// that was broken: an *signals.Error says it in words of the SDK and holds no byte that was read.

// codeOf returns the gRPC code that carries a kind of failure.
func codeOf(kind signals.ProviderErrorKind) codes.Code {
	switch kind {
	case signals.FailUnsupported:
		return codes.Unimplemented
	case signals.FailNotFound:
		return codes.NotFound
	case signals.FailInvalid:
		return codes.InvalidArgument
	case signals.FailUnavailable:
		return codes.Unavailable
	case signals.FailDeadline:
		return codes.DeadlineExceeded
	case signals.FailTooLarge:
		return codes.ResourceExhausted
	case signals.FailCanceled:
		return codes.Canceled
	case signals.FailDenied:
		return codes.PermissionDenied
	case signals.FailInternal:
	}
	return codes.Internal
}

// kindOf returns the kind of failure that a gRPC code says, and FailInternal for a code that says none.
func kindOf(code codes.Code) signals.ProviderErrorKind {
	for _, kind := range signals.ProviderErrorKinds() {
		if codeOf(kind) == code {
			return kind
		}
	}
	return signals.FailInternal
}

// providerStatus returns the status of an error that a provider returned: the code of its kind and the sentence of
// the kind.
func providerStatus(err error) error {
	kind := signals.ProviderErrorKindOf(err)
	return status.Error(codeOf(kind), kind.Sentence())
}

// callStatus returns the status of an error of a call, as the client reads it: the code that the plugin sent and the
// sentence of its kind. The plugin's message and its details are dropped, so that no text of a plugin reaches the
// host. An error that is no status is a failure of the call itself, and is read as a provider's error is.
func callStatus(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return providerStatus(err)
	}
	if st.Code() == codes.OK {
		return providerStatus(err)
	}
	return status.Error(st.Code(), kindOf(st.Code()).Sentence())
}

// requestRefused returns the status of a request that the caps refuse: InvalidArgument and the refusal, which is in
// words of the SDK.
func requestRefused(err error) error {
	return status.Error(codes.InvalidArgument, refusal("the request was refused", signals.FailInvalid, err))
}

// answerRefused returns the status of an answer that the caps refuse: Internal, because the answer is a provider's
// bug and never a frame for the host to read.
func answerRefused(err error) error {
	return status.Error(codes.Internal, refusal("the answer of the provider was refused", signals.FailInternal, err))
}

// refusal says why in the words of the SDK. An error that is not one of the SDK's refusals says the sentence of its
// kind alone.
func refusal(lead string, kind signals.ProviderErrorKind, err error) string {
	var refused *signals.Error
	if errors.As(err, &refused) {
		return lead + ": " + refused.Error()
	}
	return kind.Sentence()
}
