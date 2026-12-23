package signals_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const providerSecret = "token=abc123 at https://internal.example/path"

func TestATypedProviderErrorIsOfItsKindAndSaysTheSentenceOfItsKind(t *testing.T) {
	cause := errors.New(providerSecret)
	for _, tc := range []struct {
		kind  signals.ProviderErrorKind
		build func(error) error
	}{
		{signals.FailUnsupported, signals.Unsupported},
		{signals.FailNotFound, signals.NotFound},
		{signals.FailInvalid, signals.Invalid},
		{signals.FailUnavailable, signals.Unavailable},
		{signals.FailDeadline, signals.DeadlineExceeded},
		{signals.FailTooLarge, signals.TooLarge},
		{signals.FailDenied, signals.Denied},
	} {
		kind, build := tc.kind, tc.build
		t.Run(string(kind), func(t *testing.T) {
			err := build(cause)
			require.Equal(t, kind, signals.ProviderErrorKindOf(err))
			require.Equal(t, kind.Sentence(), err.Error())
			require.NotContains(t, err.Error(), "abc123", "the sentence is the SDK's, and not the provider's text")
			require.ErrorIs(t, err, cause, "the provider keeps its own cause for its own code")
			wrapped := fmt.Errorf("reading the pods: %w", err)
			require.Equal(t, kind, signals.ProviderErrorKindOf(wrapped), "a wrapped provider error keeps its kind")
			require.Equal(t, kind, signals.ProviderErrorKindOf(build(nil)), "a cause is optional")
		})
	}
}

func TestEveryKindHasASentenceOfItsOwn(t *testing.T) {
	require.Contains(t, signals.ProviderErrorKinds(), signals.FailDenied)
	require.NotEqual(t, signals.FailInternal.Sentence(), signals.FailDenied.Sentence())
	seen := map[string]signals.ProviderErrorKind{}
	for _, kind := range signals.ProviderErrorKinds() {
		sentence := kind.Sentence()
		require.NotEmpty(t, sentence, kind)
		require.NotContains(t, seen, sentence, "kinds %q and %q say one sentence", kind, seen[sentence])
		seen[sentence] = kind
	}
	require.Equal(t, signals.FailInternal.Sentence(), signals.ProviderErrorKind("nonsense").Sentence(),
		"a word that is no kind says the sentence of a failure")
}

func TestAnErrorThatIsNotTypedIsAnInternalFailureAndTheContextsAreTheirOwn(t *testing.T) {
	require.Equal(t, signals.FailInternal, signals.ProviderErrorKindOf(errors.New(providerSecret)))
	require.Equal(t, signals.FailDeadline, signals.ProviderErrorKindOf(context.DeadlineExceeded))
	require.Equal(t, signals.FailCanceled, signals.ProviderErrorKindOf(context.Canceled))
	require.Equal(t, signals.FailDeadline, signals.ProviderErrorKindOf(fmt.Errorf("http: %w", context.DeadlineExceeded)))
	require.Equal(t, signals.FailInternal, signals.ProviderErrorKindOf(nil), "no error is not a kind of failure")
}

func TestATypedErrorWinsOverAContextErrorInItsCause(t *testing.T) {
	err := signals.Unavailable(context.DeadlineExceeded)
	require.Equal(t, signals.FailUnavailable, signals.ProviderErrorKindOf(err))
}
