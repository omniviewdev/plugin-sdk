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
//
// Title, Description, Category and Icon describe the type to a person, and Groups
// name the sections of its form, which a Field names in its Group. All are
// optional presentation: see [Field] for its rules. Category is one of the
// Category constants. Icon is the ID of a glyph the host maps to its own picture:
// lowercase letters and digits with single interior hyphens, at most 32 bytes,
// never a URL or an image. A subtype states its own: only its fields inherit
// presentation from the base. The groups of a type are those it declares and
// those it inherits, at most eight.
type Type struct {
	ID       string
	Extends  string
	Fields   []Field
	Validate func(context.Context, Material) error
	Import   func(context.Context, ImportRequest) (ImportResult, error)
	Describe func(context.Context, Material) (Metadata, error)

	Title       string
	Description string
	Category    string
	Icon        string
	Groups      []FieldGroup
}

// Field describes a material field, not its value. Even nonsecret fields stay
// on the protected channel. Multiline is a presentation hint.
//
// Label, Help, Placeholder, Group, Default, Order and Choices are presentation:
// what the form a host draws shows for the field. All are optional, and none is
// ever part of the material. Presentation text is plain text which a host draws
// and never interprets: one line of printable UTF-8 with no leading or trailing
// space and no < or >. A Label is at most 64 bytes, Help 256, Placeholder 128 and
// Default 256. Group names a [FieldGroup] of the type, declared by it or inherited;
// a form shows the groups in the order of the type's groups. An Order from 1 to
// 1000 puts the field before those of its group which have none, lowest first;
// the others follow in declaration order, a base's fields before a subtype's.
// Choices, at most 32, are the values a person may pick: each has a Value of at
// most 128 bytes and a Label of at most 64, and no two share a Value. Default and
// Choices are hints for a form: the SDK never checks material against them and
// never supplies them for a caller. A secret or multiline field has neither, and
// a Default beside Choices is one of them. The parameters of an issuer take the
// same presentation, except a Group.
//
// A subtype which repeats an inherited field states only what it changes. It
// inherits every presentation member it leaves empty (an Order of zero is empty)
// and what it states replaces the base's, Choices as a whole list. A field which
// it makes secret or multiline inherits no Default and no Choices.
//
// Format is not presentation text: it names a kind of value from the vocabulary
// of the Format constants, and a host which does not know one treats the field as
// plain text.
//
// Presentation reaches a host which negotiated credential.presentation.v1. Toward
// any other host the SDK omits all of it and still describes the plugin. The
// fields of a [FormPrompt] carry none: such a form is refused.
type Field struct {
	Name      string
	Secret    bool
	Required  bool
	Format    string
	Multiline bool

	Label       string
	Help        string
	Placeholder string
	Group       string
	Default     string
	Order       uint32
	Choices     []Choice
}

// Slot names one consumer or issuer input and the exact types it accepts. Title
// and Description name its purpose to a person: presentation text, see [Field].
type Slot struct {
	Name        string
	Accepts     []string
	Title       string
	Description string
}

// Issuer produces leases of exactly one type. Discover returns only metadata;
// Issue and Renew return either material or a private continuation. Explicit
// and verified revocation require Revoke; verified also requires Observe.
// The SDK checks issued and renewed material against the declared schema, but
// does not run native Validate. Success does not prove key validity, target
// identity, or authorization to deliver the material.
//
// An issuer which declares revocation (Explicit or Verified) states, with every lease it issues or
// renews, how that lease is revoked: a revocation handle ([IssuedLease.RevocationHandle]), which
// Revoke and Observe receive back ([LeaseOperation.RevocationHandle]), or that nothing can end it
// early ([IssuedLease.Unrevocable]). That holds once the host negotiated
// credential.revocation-handle.v1, and a host which must not persist renewal state serves such an
// issuer only on a bind which did. A host which did not negotiate it was built before the feature:
// the issuer then returns neither and, if that host calls Revoke at all, receives its
// IssuerPrivateState, as it always did.
//
// Parameters declare the typed settings the host collects from the user and
// supplies with every Issue, such as a secrets engine's mount or a role to
// assume. Each is a Field: its Name, whether it is Required and its Format, and
// as presentation its Label, Help, Placeholder, Order, Default and Choices.
// A parameter is never secret and takes one short line of printable text, so
// registration refuses a Secret or Multiline parameter and an issuer which
// declares more than 16. Both peers check the values against these
// declarations (see [IssueRequest.Parameters]); a Default or Choices is only a
// hint for the form which collects them. A plugin which declares any
// needs a host that negotiated credential.parameters.v1; a host that did not
// is refused the plugin's declarations rather than sent a field it cannot read.
//
// Title, Description, Category and Icon describe the issuer to a person, as for a
// [Type]: optional presentation, which reaches a host that negotiated
// credential.presentation.v1 and is omitted toward any other.
//
// SignsIn says that the issuer signs in the plugin's own connections, as a
// command-line "login" does: the key of a candidate is the ID of the connection
// that it signs in. When a start of that connection needs a person to sign in, a
// host may sign it in by an interactive Issue of the candidate, whose prompts it
// presents (see [IssueRequest.Prompt]), and start the connection again once the
// Issue succeeded. The issuer keeps what the sign-in established where the
// connection reads it (a tool's token cache, say): the lease of that Issue proves
// the sign-in and is not served to the connection. Such an issuer declares at
// least one Interaction kind, and no Requires and no Parameters, since the host
// has neither to give it. SignsIn reaches a host that negotiated
// credential.prompt.v1 and is omitted toward any other, where the issuer is an
// ordinary one.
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
	SignsIn     bool
	Discover    func(context.Context) ([]Candidate, error)
	Issue       func(context.Context, IssueRequest) (IssueResult, error)
	Renew       func(context.Context, LeaseOperation) (IssueResult, error)
	Revoke      func(context.Context, LeaseOperation) (Observation, error)
	Observe     func(context.Context, LeaseOperation) (Observation, error)

	Title       string
	Description string
	Category    string
	Icon        string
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
//
// RevocationHandle is the handle which the issuer returned with this lease. Once the host and
// plugin negotiated credential.revocation-handle.v1, Revoke and Observe of an issuer which
// declares revocation (Explicit or Verified) carry it, nonempty and at most 512 bytes, and carry
// no IssuerPrivateState: the host keeps the handle for that purpose and no copy of the state. A
// lease which its issuer stated Unrevocable has no handle and is not called. Renew carries the
// state, as always, and never a handle. Without the agreement (a host built before the feature) a
// handle is refused on every call and Revoke and Observe carry the state; only wire compatibility
// keeps that, and a host which must not persist the state does not serve the issuer there. A host
// which breaks this is refused with InvalidArgument before anything is sent, and a plugin refuses
// a sender which does the same way before the issuer runs.
type LeaseOperation struct {
	protectedRendering
	callbacks *issuerCallbacks
	IssuerID  string
	// OperationID is fresh for every Renew attempt, including a resume.
	// Use PendingHandle, not a previous ID, to continue pending work.
	OperationID        string
	LeaseHandle        []byte `json:"-"`
	IssuerPrivateState []byte `json:"-"`
	RevocationHandle   []byte `json:"-"`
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
//
// RevocationHandle is what Revoke and Observe need to address this lease upstream and nothing
// more, such as a lease ID and the server which issued it. It is sensitive but not material: a host
// keeps it in a durable record, so that it can still revoke after it restarted, and keeps no copy of
// the state which renews the lease. Never put the credential, a key or anything which could serve
// it again in the handle; that is IssuerPrivateState, which a host holds in memory only. Return
// a value of its own, not IssuerPrivateState or a slice of it. The SDK refuses the one mistake it
// can see: a handle which contains, as an exact substring, the value of a secret field of this
// lease's own Material (a value of at least 8 bytes) fails Issue or Renew with DataLoss, as a leak
// of the credential. A handle which merely encodes the secret passes, so the rule above is the
// contract.
//
// Unrevocable states that nothing can end this lease before it expires, so that there is nothing to
// revoke it by and no handle: a session which its service does not let anyone cancel, or the token
// of an account which the issuer did not create. A host settles such a lease as revocation unknown
// without calling Revoke. It is a statement and not an empty handle, so that a handle which was
// merely forgotten is still refused: state exactly one of the two. Set it only where it is true,
// since it ends the host's duty to revoke.
//
// Both reach a host that negotiated credential.revocation-handle.v1; toward any other host, one
// built before the feature, the SDK omits them, whatever they hold. Toward a host that negotiated
// it, an issuer which declares revocation (Explicit or Verified) must state, with every lease it
// issues and every renewal, either a handle of 1 to 512 bytes or Unrevocable, and the statement
// of a renewal replaces the earlier one; an issuer which does not must state neither. Anything
// else fails Issue or Renew with the DataLoss class, as above, and the lease is not delivered.
type IssuedLease struct {
	protectedRendering
	Material           Material `json:"-"`
	Expiry             Expiry
	RenewAfter         time.Time
	Renewable          bool
	IssuerPrivateState []byte `json:"-"`
	MaxTTL             time.Duration
	Target             []Claim
	RevocationHandle   []byte `json:"-"`
	Unrevocable        bool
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
