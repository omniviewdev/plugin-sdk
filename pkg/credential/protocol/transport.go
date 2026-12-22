// Package protocol defines credential wire versions and feature negotiation.
// It does not register a service or install a gRPC codec.
package protocol

import (
	"slices"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// Feature is a credential transport trait, not a grant to use an operation.
// A valid name has the form credential.<name>.vN: name starts with a lowercase
// ASCII letter and uses lowercase letters, digits, and single interior hyphens;
// N is positive decimal without a leading zero. Only the constants below are
// known to this cohort. A well-formed future name can never enable behavior here.
type Feature string

// The six features below are roles and behaviors of the first release. A plugin
// advertises the roles its declarations imply. The seven after them are extensions,
// each admitting fields or behavior added after that release. A host offers the
// extensions it supports; a plugin names an extension only in answer to an offer,
// and only one that refines a role it declares. A peer which predates an extension
// offers none and is never sent what the extension admits.
const (
	// FeatureMaterial is required on both peers before any credential operation.
	FeatureMaterial Feature = "credential.material.v1"
	// FeatureTypes advertises credential type operations.
	FeatureTypes Feature = "credential.types.v1"
	// FeatureIssuers advertises issuer operations.
	FeatureIssuers Feature = "credential.issuers.v1"
	// FeatureSlots advertises named consumer slots.
	FeatureSlots Feature = "credential.slots.v1"
	// FeatureHostCallback advertises the separate host callback protocol.
	FeatureHostCallback Feature = "credential.host-callback.v1"
	// FeaturePrompt advertises host-mediated interaction.
	FeaturePrompt Feature = "credential.prompt.v1"

	// FeatureTarget admits the target a consumer reports on a source request. It
	// refines the slots role: without it a source sends no target.
	FeatureTarget Feature = "credential.target.v1"
	// FeatureAudience admits the audience (target claims) an issuer states on an
	// issued lease. It refines the issuers role.
	FeatureAudience Feature = "credential.audience.v1"
	// FeatureParameters admits issuer parameters: their declarations and the values
	// of an Issue request. It refines the issuers role. A plugin which declares a
	// parameter is not served its declarations by a peer that did not negotiate it.
	FeatureParameters Feature = "credential.parameters.v1"
	// FeatureLeaseInputs admits operation-scoped inputs on Revoke and Observe, as
	// Renew already takes them. It refines the issuers role.
	FeatureLeaseInputs Feature = "credential.lease-inputs.v1"
	// FeatureAWSCredentials admits the core.aws-credentials/v1 type ID in
	// declarations and drafts. It refines every role. A plugin which declares the
	// type is not served its declarations by a peer that did not negotiate it.
	FeatureAWSCredentials Feature = "credential.aws-credentials.v1"
	// FeaturePresentation admits the presentation members of declarations: the title,
	// description, category and icon of a type and an issuer, the groups of a type, the
	// title and description of a slot and the label, help, placeholder, group, default,
	// order and choices of a field. It refines every role. Toward a peer that did not
	// negotiate it a plugin omits them and is still described; it is no condition of
	// loading. A peer refuses presentation from one that did not negotiate it.
	FeaturePresentation Feature = "credential.presentation.v1"
	// FeatureRevocationHandle admits the revocation handle: the one value an issuer which declares
	// revocation returns with each lease, or the statement that the lease is unrevocable in its place,
	// and a host returns to it on Revoke and Observe in place of the issuer's private state. It refines
	// the issuers role. A host then keeps in its durable revocation record only what Revoke needs, never
	// the state which renews the lease, and serves a revoking issuer only on a bind which negotiated it.
	FeatureRevocationHandle Feature = "credential.revocation-handle.v1"
)

const featureCount = 13

// KnownFeatures returns every transport trait of this cohort, in lexical order. Each call returns a new slice.
func KnownFeatures() []Feature {
	names := knownFeatures()
	return slices.Clone(names[:])
}

// NegotiatedFeatures returns the extensions that a plugin can do without: a host offers the ones it supports and a
// plugin names one only in answer to an offer, and a plugin that names one still loads against a host that offers
// none. Each falls back to what the first release did: without the target a source sends none, without the audience
// the plugin drops the claims it would state, without the lease inputs Revoke and Observe carry none, without the
// presentation the declarations are shown plain, and without the revocation handle a revoking issuer keeps its own
// state. The AWS type and the parameters are not here: a declaration that uses either needs the extension, and a host
// that did not negotiate it refuses to bind the plugin (see needs in the manager). The six roles are not here either.
// Each call returns a new slice, in lexical order.
func NegotiatedFeatures() []Feature {
	return []Feature{FeatureAudience, FeatureLeaseInputs, FeaturePresentation, FeatureRevocationHandle, FeatureTarget}
}

// knownFeatures fixes the lexical order of agreed names without shared mutable state.
func knownFeatures() [featureCount]Feature {
	return [...]Feature{
		FeatureAudience, FeatureAWSCredentials, FeatureHostCallback, FeatureIssuers, FeatureLeaseInputs,
		FeatureMaterial, FeatureParameters, FeaturePresentation, FeaturePrompt, FeatureRevocationHandle,
		FeatureSlots, FeatureTarget, FeatureTypes,
	}
}

// NegotiationError classifies a failed handshake without retaining peer input.
type NegotiationError uint8

const (
	// ErrUnsupportedVersion means at least one peer did not offer this SDK's contract.CredentialWire.
	ErrUnsupportedVersion NegotiationError = iota + 1
	// ErrInvalidFeatures means a feature list exceeded the wire limit or a name was malformed.
	ErrInvalidFeatures
	// ErrRequiredFeature means a required trait, including material, was not mutually supported.
	ErrRequiredFeature
)

// Error returns a fixed diagnostic, never an advertised name or other peer data.
func (r NegotiationError) Error() string {
	switch r {
	case ErrUnsupportedVersion:
		return "unsupported credential protocol version"
	case ErrInvalidFeatures:
		return "invalid credential feature set"
	case ErrRequiredFeature:
		return "required credential feature unavailable"
	default:
		return "credential negotiation refused"
	}
}

// Negotiate returns the mutually advertised known features in lexical order.
// Both versions must equal contract.CredentialWire. FeatureMaterial is always required; every
// other required feature must also be known and advertised by both peers.
// Unknown, well-formed optional names add nothing. Lists have set semantics:
// repetitions add no support, but count toward the input limit. Negotiation
// neither replaces byte-level admission nor authorizes a bind or material use.
// A refusal returns a nil set and a NegotiationError, never a partial result.
func Negotiate(localVersion, remoteVersion uint32, local, remote, required []Feature) ([]Feature, error) {
	if localVersion != contract.CredentialWire || remoteVersion != contract.CredentialWire {
		return nil, ErrUnsupportedVersion
	}
	names := knownFeatures()
	supported, _, err := readFeatures(&names, local)
	if err != nil {
		return nil, err
	}
	offered, _, err := readFeatures(&names, remote)
	if err != nil {
		return nil, err
	}
	needed, unknownRequired, err := readFeatures(&names, required)
	if err != nil {
		return nil, err
	}
	if unknownRequired {
		return nil, ErrRequiredFeature
	}
	count := 0
	for i := range names {
		supported[i] = supported[i] && offered[i]
		if supported[i] {
			count++
		} else if names[i] == FeatureMaterial || needed[i] {
			return nil, ErrRequiredFeature
		}
	}
	agreed := make([]Feature, 0, count)
	for i, ok := range supported {
		if ok {
			agreed = append(agreed, names[i])
		}
	}
	return agreed, nil
}

// readFeatures projects a bounded list onto the known vocabulary. It records
// unknown names only as a bit; an unknown required name cannot be satisfied.
func readFeatures(names *[featureCount]Feature, features []Feature) ([featureCount]bool, bool, error) {
	var known [featureCount]bool
	var unknown bool
	if len(features) > cw.MaxFeatures {
		return known, false, ErrInvalidFeatures
	}
	for _, f := range features {
		if i := slices.Index(names[:], f); i >= 0 {
			known[i] = true
		} else if !cw.ValidFeature(string(f)) {
			return known, false, ErrInvalidFeatures
		} else {
			unknown = true
		}
	}
	return known, unknown, nil
}
