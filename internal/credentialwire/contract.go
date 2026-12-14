// Package credentialwire defines the credential wire vocabulary and admission limits.
// It has no dependency on a transport, generated messages, or the public SDK.
package credentialwire

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/internal/identity"
)

const (
	// Namespace identifies the descriptor package subject to credential admission.
	Namespace = "omniview.sdk.credential.v1"
	// Version identifies the exact wire cohort; equal unsupported versions cannot negotiate.
	Version uint32 = 1
	// MaxFrameBytes bounds the encoded body before decoding. Sixteen full 64 KiB
	// values fill 1 MiB before keys or framing, independent of the field count cap.
	MaxFrameBytes = 1 << 20
	// MaxMaterialBytes admits the measured 19,640-byte RSA-4096 PEM chain or
	// 18,709-byte signed OpenSSH certificate intact; each private key is a separate field.
	MaxMaterialBytes = 64 << 10
	// MaxMaterialFields caps the number of separately named values in a credential.
	MaxMaterialFields = 32
	// MaxTypes bounds schema declarations admitted from one inventory.
	MaxTypes = 64
	// MaxIssuers bounds issuer declarations admitted from one inventory.
	MaxIssuers = 64
	// MaxSlots limits the number of distinct requirements in one slot list.
	MaxSlots = 32
	// MaxSources limits the number of scoped references a single operation can attach.
	MaxSources = 32
	// MaxCandidates keeps a discovery pull bounded even for metadata-only candidates.
	MaxCandidates = 128
	// MaxClaims caps the number of target assertions that require inspection.
	MaxClaims = 32
	// MaxParentLeases bounds the direct dependencies recorded for one issued lease.
	MaxParentLeases = 16
	// MaxScopeEntries bounds the reserved scope list without enabling its use.
	MaxScopeEntries = 32
	// MaxPrincipalChain bounds the reserved delegation chain without enabling its use.
	MaxPrincipalChain = 8
	// MaxIDBytes bounds ordinary wire identifiers, including local issuer and slot names.
	MaxIDBytes = 128
	// MaxPluginIDBytes admits a full 255-byte filesystem component. State uses the
	// same component grammar but does not itself impose a wire length limit.
	MaxPluginIDBytes = 255
	// MaxTypeIDBytes bounds the complete namespace.name/vN. A 255-byte plugin ID
	// and 128-byte local name still leave 126 decimal version digits after punctuation.
	MaxTypeIDBytes = 512
	// MaxConnectionIDBytes matches native metadata. Existing provider-defined
	// connection IDs (such as a 143-byte EKS context) must not be truncated.
	MaxConnectionIDBytes = identity.MaxConnectionIDBytes
	// MaxLabelBytes keeps a metadata label small enough for bounded presentation.
	MaxLabelBytes = 256
	// MaxClaimBytes prevents one target assertion from carrying a bulk value.
	MaxClaimBytes = 512
	// MaxPendingBytes limits the continuation data the host may retain for a pending operation.
	MaxPendingBytes = 4 << 10
	// MaxPrivateStateBytes limits sealed state returned to the issuing plugin.
	MaxPrivateStateBytes = 16 << 10
	// MaxPromptAnswerBytes keeps protected answers at the original 16 KiB limit;
	// accepting larger certificates does not expand the prompt channel.
	MaxPromptAnswerBytes = 16 << 10
	// MaxImportBytes admits the measured 204,549-byte eight-context inline kubeconfig
	// as a document, not a material field. Import larger configurations by context.
	MaxImportBytes = 512 << 10
	// MaxHandleBytes keeps ordinary opaque lease and source references bounded.
	MaxHandleBytes = 512
	// MaxRevocationHandleBytes bounds the revocation handle an issuer returns with a lease and a host
	// returns to it on Revoke and Observe: what the issuer needs to end one upstream lease (a lease ID
	// and the server which issued it), never the credential or the state which renews it. A host keeps
	// it in a durable record, so it stays as small as the lease handle it travels beside.
	MaxRevocationHandleBytes = 512
	// MinSecretLeakBytes is the shortest value of a secret field of a lease's material which its revocation
	// handle is checked for: a handle which contains one is refused as a leak of the credential. A shorter
	// value could be there by chance, in a handle which is nothing but a lease ID and a server.
	MinSecretLeakBytes = 8
	// MaxURLBytes limits each proposed destination before destination policy is applied.
	MaxURLBytes = 2048
	// MaxFeatures bounds work per advertisement, including names not known to this cohort.
	MaxFeatures = 32
	// MaxDepth bounds the admission stack for nested messages.
	MaxDepth = 8
	// MaxFrameFields bounds work for many tiny fields across an entire frame.
	MaxFrameFields = 16384
	// MaxFrameNodes bounds the number of message nodes visited across an entire frame.
	MaxFrameNodes = 4096
	// MaxImportDrafts bounds each collection of proposals in one import preview.
	MaxImportDrafts = 32
	// MaxPromptKinds is the number of distinct v1 interaction variants.
	MaxPromptKinds = 4
	// MaxParameters bounds the typed parameters one issuer declares.
	MaxParameters = 16
	// MaxParameterBytes bounds one parameter value. A parameter is a short setting,
	// never bulk data; a URL (MaxURLBytes) or an AWS role ARN fits.
	MaxParameterBytes = 2 << 10
	// MaxTitleBytes bounds the title of a type, issuer, slot or group and the label of a field
	// or choice: presentation text a person reads at a glance.
	MaxTitleBytes = 64
	// MaxHelpBytes bounds a description or the help of a field.
	MaxHelpBytes = 256
	// MaxPlaceholderBytes bounds the example of a field's value.
	MaxPlaceholderBytes = 128
	// MaxDefaultBytes bounds a field's default value. It fits MaxParameterBytes, so the default of
	// a parameter is always a value the peers admit for it.
	MaxDefaultBytes = 256
	// MaxChoiceValueBytes bounds the value of one choice.
	MaxChoiceValueBytes = 128
	// MaxChoices bounds the choices of one field.
	MaxChoices = 32
	// MaxGroups bounds the groups of one type, declared or inherited.
	MaxGroups = 8
	// MaxGroupBytes bounds the name of a group.
	MaxGroupBytes = 64
	// MaxIconBytes bounds a glyph ID.
	MaxIconBytes = 32
	// MaxFieldOrder bounds the position of a field among those shown together.
	MaxFieldOrder = 1000
)

// V1 names shared by raw admission and native credential declarations.
const (
	Bearer        = "core.bearer/v1" // #nosec G101 -- Public schema ID, not a credential value.
	Basic         = "core.basic/v1"
	X509          = "core.x509/v1"
	SSHKey        = "core.ssh-key/v1"
	SSHCert       = "core.ssh-cert/v1"
	OAuthTokenSet = "core.oauth-token-set/v1" // #nosec G101 -- Public schema ID, not a credential value.
	Opaque        = "core.opaque/v1"
	// AWSCredentials is admitted only by a peer that negotiated credential.aws-credentials.v1.
	AWSCredentials = "core.aws-credentials/v1" // #nosec G101 -- Public schema ID, not a credential value.

	TTLBound = "ttl-bound"
	Explicit = "explicit"
	Verified = "verified"

	// StoredIssuer is the issuer name a host stamps on a lease from its protected
	// store. It is a valid issuer name on a lease, never a declarable one.
	StoredIssuer = "stored"

	DeviceCode      = "device-code"
	OpenURL         = "open-url"
	FormMFA         = "form-mfa"
	ApprovalPending = "approval-pending"

	Active      = "active"
	Revoked     = "revoked"
	Unknown     = "unknown"
	Unavailable = "unavailable"

	CredentialRequired       = "CREDENTIAL_REQUIRED" // #nosec G101 -- Public status classification.
	ReauthenticationRequired = "REAUTHENTICATION_REQUIRED"
	AccessRequired           = "ACCESS_REQUIRED"
)

// The closed list of categories a type or an issuer may name, admitted only after
// credential.presentation.v1 was negotiated. A new category needs a new feature version.
const (
	CategoryToken         = "token"
	CategoryLogin         = "login"
	CategoryCertificate   = "certificate"
	CategorySSH           = "ssh"
	CategoryCloud         = "cloud"
	CategoryKubernetes    = "kubernetes"
	CategoryDatabase      = "database"
	CategorySourceControl = "source-control"
	CategoryOther         = "other"
)

// ValidPromptKind admits only a v1 interaction declaration, never a grant to prompt.
func ValidPromptKind(kind string) bool {
	switch kind {
	case DeviceCode, OpenURL, FormMFA, ApprovalPending:
		return true
	default:
		return false
	}
}

// ValidText admits nonempty printable UTF-8. Callers impose the field's byte limit.
func ValidText(value string) bool {
	if value == "" {
		return false
	}
	for len(value) != 0 {
		r, n := utf8.DecodeRuneInString(value)
		if r == utf8.RuneError && n == 1 || !unicode.IsPrint(r) {
			return false
		}
		value = value[n:]
	}
	return true
}

// ValidPresentation admits plain text for a person to read: nonempty printable UTF-8 on one line,
// with no leading or trailing space and no angle bracket, which would open or close markup. A host
// draws it as text and never interprets it. Callers impose the member's byte limit.
func ValidPresentation(value string) bool {
	return ValidText(value) && value[0] != ' ' && value[len(value)-1] != ' ' && !strings.ContainsAny(value, "<>")
}

// ValidCategory admits only the closed list of categories.
func ValidCategory(category string) bool {
	switch category {
	case CategoryToken, CategoryLogin, CategoryCertificate, CategorySSH, CategoryCloud, CategoryKubernetes,
		CategoryDatabase, CategorySourceControl, CategoryOther:
		return true
	default:
		return false
	}
}

// ValidIconID admits the ID of a glyph, never a URL or a path: slot-name syntax, up to MaxIconBytes.
func ValidIconID(icon string) bool { return len(icon) <= MaxIconBytes && validName(icon, false) }

// ValidGroupName admits the name of a field group: slot-name syntax, up to MaxGroupBytes.
func ValidGroupName(name string) bool { return len(name) <= MaxGroupBytes && validName(name, false) }

// ValidTypeID accepts namespace.name/vN references. Only the eight canonical
// v1 IDs below exist in the reserved core namespace; none can be declared. The
// eighth, AWSCredentials, was added after the first release: this syntax admits
// it, and a peer sends it only after negotiating credential.aws-credentials.v1.
func ValidTypeID(id string) bool {
	switch id {
	case Bearer, Basic, X509, SSHKey, SSHCert, OAuthTokenSet, Opaque, AWSCredentials:
		return true
	default:
		return ValidDeclaredTypeID(id)
	}
}

// ValidPluginID admits the installed state-component grammar within the wire
// byte limit. It does not look up, normalize, or establish ownership of an ID.
func ValidPluginID(id string) bool {
	return len(id) <= MaxPluginIDBytes && identity.ClassifyComponent(id) == identity.ComponentValid
}

// ValidDeclaredTypeID checks syntax, not ownership. The last dot separates the
// full installed plugin ID from the slot-style local name. Only the exact core
// namespace is reserved. N is positive decimal with no leading zero; its only
// size limit is the byte budget for the entire ID.
func ValidDeclaredTypeID(id string) bool {
	if len(id) > MaxTypeIDBytes {
		return false
	}
	qualified, version, ok := strings.Cut(id, "/v")
	if !ok || !validVersionNumber(version) {
		return false
	}
	dot := strings.LastIndexByte(qualified, '.')
	if dot < 0 {
		return false
	}
	namespace := qualified[:dot]
	return namespace != "core" && ValidPluginID(namespace) && ValidSlot(qualified[dot+1:])
}

// ValidSlot accepts [a-z][a-z0-9]*(-[a-z0-9]+)*, up to MaxIDBytes bytes.
func ValidSlot(name string) bool { return validName(name, false) }

// ValidIssuer accepts a local issuer name with the same grammar as a slot.
// The plugin namespace is a separate field on issuer references.
func ValidIssuer(name string) bool { return validName(name, false) }

// ValidFeature admits the syntax credential.<slot-name>.vN, with a positive
// decimal N and no leading zero. Valid syntax does not imply a known feature.
func ValidFeature(feature string) bool {
	if len(feature) > MaxIDBytes {
		return false
	}
	rest, ok := strings.CutPrefix(feature, "credential.")
	if !ok {
		return false
	}
	name, version, ok := strings.Cut(rest, ".v")
	return ok && validName(name, false) && validVersionNumber(version)
}

// ValidFieldName uses slot-name syntax, also permitting an interior underscore
// as a separator (as in private_key). Separators cannot be adjacent.
func ValidFieldName(name string) bool { return validName(name, true) }

func validName(s string, allowUnderscore bool) bool {
	if len(s) == 0 || len(s) > MaxIDBytes || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	separator := false
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9':
			separator = false
		case !separator && (c == '-' || allowUnderscore && c == '_'):
			separator = true
		default:
			return false
		}
	}
	return !separator
}

func validVersionNumber(s string) bool {
	if len(s) == 0 || s[0] < '1' || s[0] > '9' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ValidRevocation admits only the three defined revocation assurance classes.
func ValidRevocation(class string) bool {
	switch class {
	case TTLBound, Explicit, Verified:
		return true
	default:
		return false
	}
}

// ValidDelivery requires explicit material delivery in v1. The injected and
// identity modes are reserved, not fallbacks for a missing or unknown mode.
func ValidDelivery(mode string) bool { return mode == "material" }

// ValidFailureCode admits only reviewed codes for a credential status detail.
func ValidFailureCode(code string) bool {
	switch code {
	case CredentialRequired, ReauthenticationRequired, AccessRequired:
		return true
	default:
		return false
	}
}
