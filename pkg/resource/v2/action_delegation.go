package resourcev2

import (
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// The sentences of a refused delegation. Each is fixed and public: none carries a token,
// an owner, a connection or an action ID.
const (
	delegationTargetSentence = "A delegation token needs a connection action."
	delegationMalformed      = "Invalid delegation token."
	delegationDeclaredNot    = "The action takes no delegation."
	delegationStreamSentence = "A delegated action cannot stream or preview."
	delegationInactive       = "The delegated action is not active."
)

// DelegationNotActive is the refusal of a call that holds no live delegation: a delegated
// action sent without its token, a token already in use by another call, a token whose
// call has ended, or no binding to carry it. Its code is DELEGATION_NOT_ACTIVE and its
// sentence is fixed, so it never says which of these happened.
func DelegationNotActive() error { return NewError("DELEGATION_NOT_ACTIVE", delegationInactive) }

// CheckActionDelegation requires a request and the descriptor that admits it to agree on
// delegation, in both directions: a descriptor that names a ConnectionOwner runs only with
// the host's token, and a token reaches only such a descriptor. A nil descriptor admits no
// token: only a described connection action can name an owner. It runs before any provider
// code, so a refused call never reaches the provider.
func CheckActionDelegation(request ActionRequest, descriptor *sdkaction.Descriptor) error {
	owned := descriptor != nil && descriptor.ConnectionOwner != ""
	switch {
	case owned && !request.Delegated():
		return DelegationNotActive()
	case !owned && request.Delegated():
		return invalid(delegationDeclaredNot)
	}
	return nil
}

// validateDelegatedDescriptor refuses a delegated action that streams or previews. The
// host binds a delegation to one finite call: a stream outlives its first reply, and a
// preview is a second call under the same token.
func validateDelegatedDescriptor(descriptor *sdkaction.Descriptor) error {
	if descriptor.ConnectionOwner != "" && (descriptor.Streaming || descriptor.Preview != "") {
		return invalid(delegationStreamSentence)
	}
	return nil
}
