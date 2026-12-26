package resourcev2

import "github.com/omniviewdev/plugin-sdk/internal/actionoutcome"

// WriteRefused marks err as proof that the write it answers was not made: a refusal that came instead of the write,
// or before it. A handler of a mutation or an action marks only a client error (4xx) of its backend other than a
// request that timed out, and its own refusals of a write that it never sent. A host reads every error of a write
// that does not carry this proof as one of an unknown outcome.
func WriteRefused(err error) error {
	if err == nil {
		return nil
	}
	return actionoutcome.MarkRefused(err)
}

// IsWriteRefused reports whether err carries proof that nothing was written. An error that also says that the outcome
// is unknown carries none.
func IsWriteRefused(err error) bool { return actionoutcome.IsRefused(err) }
