package resourcev2

import "github.com/omniviewdev/plugin-sdk/internal/actionoutcome"

// WriteRefused marks err as proof that the write it answers was not made: a refusal that came instead of the write,
// or before it. Only a handler that has written nothing so far may use it: the refusal of a second write proves
// nothing of the first. It marks a client error (4xx) of its backend other than a request that timed out, and its own
// refusal of a write that it never sent.
//
// A host decides how a failed write ended in this order: an unknown mark says that nobody knows; else this proof says
// that nothing was written; else the host judges by the class of the error, and takes RESOURCE_LIMIT as unknown. A
// plugin that gives no proof is judged by its classes, as before.
func WriteRefused(err error) error {
	if err == nil {
		return nil
	}
	return actionoutcome.MarkRefused(err)
}

// IsWriteRefused reports whether err carries proof that nothing was written. An error that also says that the outcome
// is unknown carries none.
func IsWriteRefused(err error) bool { return actionoutcome.IsRefused(err) }
