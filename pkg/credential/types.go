package credential

import (
	"context"
	"slices"
	"time"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

// PluginOpts declares a plugin's credential types, issuers, and consumer slots.
// At least one role must be nonempty. A declaration is not a grant.
// Register before serving. The SDK snapshots declaration slices; it does not
// clone callback state. Callbacks may run concurrently, borrow their input
// for one call and transfer their result to the SDK. Do not retain inputs,
// mutate returned bytes or put any protected content in metadata or errors.
// Callbacks receive cancellation, a deadline if supplied, and trace linkage;
// no ambient plugin context or gRPC metadata. Protected request and result
// values share [Material]'s rendering limits: never pass them to log sinks.
type PluginOpts struct {
	Types   []Type
	Issuers []Issuer
	Slots   []Slot
}

// Type declares a plugin-owned schema. Extends, when set, names an exact base
// type. The explicit Validate operation checks the effective schema, then runs
// native validators base first. Describe and Import are optional; neither may
// put material into metadata. The SDK checks Describe inputs and imported
// drafts structurally without running Validate or authorizing their use.
type Type struct {
	ID       string
	Extends  string
	Fields   []Field
	Validate func(context.Context, Material) error
	Import   func(context.Context, ImportRequest) (ImportResult, error)
	Describe func(context.Context, Material) (Metadata, error)
}

// Field describes a material field, not its value. Even nonsecret fields stay
// on the protected channel. Multiline is a presentation hint.
type Field struct {
	Name      string
	Secret    bool
	Required  bool
	Format    string
	Multiline bool
}

// Slot names one consumer or issuer input and the exact types it accepts.
type Slot struct {
	Name    string
	Accepts []string
}

// Issuer produces leases of exactly one type. Discover returns only metadata;
// Issue and Renew return either material or a private continuation. Explicit
// and verified revocation require Revoke; verified also requires Observe.
// The SDK checks issued and renewed material against the declared schema, but
// does not run native Validate. Success does not prove key validity, target
// identity, or authorization to deliver the material.
//
// Parameters declare the typed settings the host collects from the user and
// supplies with every Issue, such as a secrets engine's mount or a role to
// assume. Each is a Field: its Name, whether it is Required and its Format.
// A parameter is never secret and takes one short line of printable text, so
// registration refuses a Secret or Multiline parameter and an issuer which
// declares more than 16. Both peers check the values against these
// declarations (see [IssueRequest.Parameters]). A plugin which declares any
// needs a host that negotiated credential.parameters.v1; a host that did not
// is refused the plugin's declarations rather than sent a field it cannot read.
//
// The ID "stored" is reserved for the leases a host serves from its own store:
// registration refuses an issuer with that ID.
type Issuer struct {
	ID          string
	Produces    string
	Requires    []Slot
	Parameters  []Field
	Revocation  RevocationClass
	Interaction []PromptKind
	Discover    func(context.Context) ([]Candidate, error)
	Issue       func(context.Context, IssueRequest) (IssueResult, error)
	Renew       func(context.Context, LeaseOperation) (IssueResult, error)
	Revoke      func(context.Context, LeaseOperation) (Observation, error)
	Observe     func(context.Context, LeaseOperation) (Observation, error)
}

// RevocationClass is the assurance an issuer can provide about upstream revocation.
type RevocationClass string

const (
	// TTLBound means the issuer has no remote kill switch.
	TTLBound RevocationClass = cw.TTLBound
	// Explicit means the issuer can ask the upstream service to revoke a lease.
	Explicit RevocationClass = cw.Explicit
	// Verified means the issuer can also observe authoritative confirmation.
	Verified RevocationClass = cw.Verified
)

// PromptKind declares a supported interaction, not permission to prompt.
type PromptKind string

const (
	// KindDeviceCode identifies a device-code sign-in.
	KindDeviceCode PromptKind = cw.DeviceCode
	// KindOpenURL identifies an HTTPS sign-in with a host-bound loopback response.
	KindOpenURL PromptKind = cw.OpenURL
	// KindFormMFA identifies a protected form or MFA challenge.
	KindFormMFA PromptKind = cw.FormMFA
	// KindApprovalPending identifies an external approval in progress.
	KindApprovalPending PromptKind = cw.ApprovalPending
)

// Claim describes a target for host review. It is not proof of identity or authorization.
//
// A claim is public: a host displays and compares it. Never put a secret, a user name or a request
// path or query in one, and keep its value short: the wire refuses a value over 512 bytes.
//
// The target a consumer reports ([WithTarget]) and the audience an issuer names (IssuedLease.Target) use
// one kind, [ClaimOrigin], with the value [Origin] builds in canonical form; a peer which negotiated
// either feature refuses another kind or spelling. The claims in a candidate's [Metadata] and in an
// [IssueRequest] keep their free-form kinds.
type Claim struct {
	Kind  string
	Value string
}

// PrivilegeTier orders candidates only within one issuer's named scale.
// Zero is a valid ordinal. A tier is never an authorization input.
type PrivilegeTier struct {
	Scale   string
	Ordinal uint32
}

// Metadata is the credential description offered for host review. Never copy
// material or unchecked provider output into labels, provenance, or claims.
type Metadata struct {
	Type          string
	IdentityLabel string
	Provenance    string
	PrivilegeTier *PrivilegeTier
	TargetClaims  []Claim
}

// Candidate identifies one issuable credential within its issuer, without material.
type Candidate struct {
	Key      string
	Metadata Metadata
}

// OneCandidate builds a Discover callback for a fixed candidate. Set
// metadata.Type to the issuer's exact output type and supply the actual target
// claims, if any. Neither the caller nor a discovery result can mutate the snapshot.
func OneCandidate(key string, metadata Metadata) func(context.Context) ([]Candidate, error) {
	metadata = snapshotCandidateMetadata(metadata)
	return func(ctx context.Context) ([]Candidate, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return []Candidate{{Key: key, Metadata: snapshotCandidateMetadata(metadata)}}, nil
	}
}

func snapshotCandidateMetadata(m Metadata) Metadata {
	m.TargetClaims = slices.Clone(m.TargetClaims)
	if m.PrivilegeTier != nil {
		tier := *m.PrivilegeTier
		m.PrivilegeTier = &tier
	}
	return m
}

// ImportRequest carries a protected foreign document, including on parse
// failure. Do not log it, execute helpers, or resolve external secret paths.
type ImportRequest struct {
	protectedRendering
	Type     string
	Document []byte `json:"-"`
}

// ImportResult proposes drafts to the trusted host. The host separates reviewed
// metadata from material before preview; returning drafts does not create a binding.
type ImportResult struct {
	protectedRendering
	Credentials []CredentialDraft `json:"-"`
	Connections []ConnectionDraft
}

// CredentialDraft carries protected material. Key is local to this import result.
type CredentialDraft struct { //nolint:revive // The author API distinguishes CredentialDraft from ConnectionDraft.
	protectedRendering
	Key      string
	Metadata Metadata
	Material Material `json:"-"`
}

// ConnectionDraft proposes a connection and maps consumer slot names to
// credential draft keys in the same result. It never starts a native client.
type ConnectionDraft struct {
	Plugin   string
	Label    string
	Endpoint string
	Slots    map[string]string
}

// IssueRequest asks the issuer to issue or resume one selected candidate.
// Silent forbids interaction. A positive MaxTTL bounds expiry from request
// receipt at the plugin, before issuer work.
// Zero means the bound was not supplied, not an unlimited grant.
// Honor a positive bound before issuing upstream, or fail without issuing;
// the SDK rejects an overlong lease rather than shortening it.
// Inputs is host-side only: issuer callbacks receive a nil Inputs slice and
// use [IssueRequest.Input] to obtain an authorized input lease. A nonempty
// ProtectedPromptAnswer is secret and belongs only to this authorized resume.
type IssueRequest struct {
	protectedRendering
	callbacks    *issuerCallbacks
	IssuerID     string
	CandidateKey string
	// OperationID identifies this attempt. The host must mint a fresh ID
	// for every Issue, including a resume. PendingHandle carries continuity.
	OperationID   string
	Silent        bool
	PendingHandle []byte `json:"-"`
	Target        []Claim
	// Parameters holds the values of the issuer's declared [Issuer.Parameters],
	// by name. The SDK has checked them on both peers before the issuer runs:
	// every name is declared, every required parameter is present, and each value
	// is nonempty, one line of printable text and at most 2,048 bytes. A
	// parameter is a setting, never a secret. A host sets it from what the user
	// entered; a resume repeats the first attempt's values.
	Parameters map[string]string
	MaxTTL     time.Duration

	Inputs                []SourceRef `json:"-"`
	ProtectedPromptAnswer []byte      `json:"-"`
}

// LeaseOperation addresses an exact lease revision for renewal, revocation,
// or observation. Only the originating issuer may receive its sealed state.
// On renewal, MaxTTL has the same meaning as in [IssueRequest].
// Inputs is host-side only and nil in native callbacks; call [LeaseOperation.Input]
// during Renew, and during Revoke or Observe once the host and plugin negotiated
// credential.lease-inputs.v1. Without it, Inputs is refused on Revoke and
// Observe. ProtectedPromptAnswer is always refused there, and neither can prompt.
type LeaseOperation struct {
	protectedRendering
	callbacks *issuerCallbacks
	IssuerID  string
	// OperationID is fresh for every Renew attempt, including a resume.
	// Use PendingHandle, not a previous ID, to continue pending work.
	OperationID        string
	LeaseHandle        []byte `json:"-"`
	IssuerPrivateState []byte `json:"-"`
	PendingHandle      []byte `json:"-"`
	Revision           uint64
	Silent             bool
	MaxTTL             time.Duration

	Inputs                []SourceRef `json:"-"`
	ProtectedPromptAnswer []byte      `json:"-"`
}

// IssueResult is an issued lease or a pending continuation, never both.
type IssueResult interface {
	issueResult()
}

// IssuedLease returns material to the trusted host, not directly to a
// consumer. IssuerPrivateState never enters the consumer lease. RenewAfter and
// MaxTTL are optional; their zero values mean absent. A positive MaxTTL
// bounds expiry from request receipt at the plugin and cannot exceed a
// positive requested MaxTTL. The host checks remaining TTL on response receipt.
//
// Target names the targets this lease is valid for, its audience, so that the
// host can compare it with the target it authorized. It is the issuer's own
// statement, neither proof of identity nor a grant, and it is public: never put
// a secret in it. It reaches a host that negotiated credential.audience.v1;
// toward any other host the SDK omits it, whatever it holds, and issuance
// proceeds as without it. Toward a host that negotiated it, at most 32 distinct
// [ClaimOrigin] claims in canonical form (see [Origin]) are admitted: anything
// else fails Issue or Renew with the DataLoss class and the lease is not
// delivered. So does every other lease the SDK refuses to deliver (material which
// breaks its schema, an expiry beyond the bound asked for, a lease which has
// already expired); a panic, or an unclassified error, in the issuer's own code is Internal. The
// issuer never sees this failure: the SDK raises it after the issuer returns,
// and no error value crosses to the host.
type IssuedLease struct {
	protectedRendering
	Material           Material `json:"-"`
	Expiry             Expiry
	RenewAfter         time.Time
	Renewable          bool
	IssuerPrivateState []byte `json:"-"`
	MaxTTL             time.Duration
	Target             []Claim
}

func (IssuedLease) issueResult() {}

// Issued packages material with its explicit expiry without copying the bytes.
func Issued(m Material, e Expiry) IssuedLease {
	return IssuedLease{Material: m, Expiry: e}
}

// Pending returns protected continuation state and a positive retry hint.
// A continuation is not material and does not imply that approval succeeded.
type Pending struct {
	protectedRendering
	Handle     []byte `json:"-"`
	RetryAfter time.Duration
}

func (Pending) issueResult() {}

// Expiry selects one of three distinct lease expiry models. Its zero value is
// unspecified and invalid in a result. None of the models proves remote validity.
type Expiry struct {
	at   time.Time
	kind expiryKind
}

type expiryKind uint8

const (
	expiryAt expiryKind = iota + 1
	expiryStatic
	expiryUnknownUntilRejected
)

// Until sets an absolute upper bound on delivery. Even time.Time{} selects a
// timestamp, not static or unknown expiry.
func Until(at time.Time) Expiry { return Expiry{at: at, kind: expiryAt} }

// Static marks material with no time-based deadline, such as a pasted secret.
func Static() Expiry { return Expiry{kind: expiryStatic} }

// UnknownUntilRejected marks a lease whose expiry time is not known.
func UnknownUntilRejected() Expiry { return Expiry{kind: expiryUnknownUntilRejected} }

// ExpiresAt returns the deadline only when Until selected an absolute timestamp.
func (e Expiry) ExpiresAt() (time.Time, bool) { return e.at, e.kind == expiryAt }

// IsStatic reports whether the issuer explicitly selected static expiry.
func (e Expiry) IsStatic() bool { return e.kind == expiryStatic }

// IsUnknownUntilRejected reports whether the issuer explicitly selected unknown expiry.
func (e Expiry) IsUnknownUntilRejected() bool { return e.kind == expiryUnknownUntilRejected }

// Observation reports the upstream lease state at ObservedAt, not cache or client readiness.
type Observation struct {
	Outcome    ObservationOutcome
	ObservedAt time.Time
}

// ObservationOutcome is the issuer's observation, not authorization to deliver a lease.
type ObservationOutcome string

const (
	// ObservationActive reports an upstream grant observed to be active.
	ObservationActive ObservationOutcome = cw.Active
	// ObservationRevoked reports an upstream revocation confirmed by the issuer.
	ObservationRevoked ObservationOutcome = cw.Revoked
	// ObservationUnknown means the issuer cannot determine the state.
	ObservationUnknown ObservationOutcome = cw.Unknown
	// ObservationUnavailable means the upstream observation is unavailable.
	ObservationUnavailable ObservationOutcome = cw.Unavailable
)
