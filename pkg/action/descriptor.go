package action

import (
	"slices"
	"time"
)

// Effect describes what running an action does. It does not grant authority.
type Effect string

const (
	EffectRead        Effect = "read"        // Does not change the target.
	EffectWrite       Effect = "write"       // Changes the target.
	EffectDestructive Effect = "destructive" // Deletes, evicts, or cannot reliably be undone.
	EffectOpenUI      Effect = "open-ui"     // Opens local presentation without starting remote work.
)

// Scope describes the target an action needs. It cannot widen a caller's access.
type Scope string

const (
	ScopeInstance   Scope = "instance"   // An exact resource instance.
	ScopeType       Scope = "type"       // A resource type, without an instance.
	ScopeConnection Scope = "connection" // A connection, without a resource type.
	ScopePlugin     Scope = "plugin"     // The plugin, without a connection.
)

// Cancellation describes what cancelling a run does. Empty offers no Cancel.
// Neither mode promises to undo work already done.
type Cancellation string

const (
	CancellationStop   Cancellation = "stop"   // Requests that the native work stop.
	CancellationDetach Cancellation = "detach" // Ends observation while native work continues.
)

// PreviewMode says how a plugin answers a preview of an action: what running it
// would change, said without changing it. Empty declares no preview.
type PreviewMode string

const (
	// PreviewDryRun says the plugin answers a dry run of the action: the same request,
	// taken as far as the write and no further, answered as a Preview. A dry run is
	// served by the provider's PreviewAction and never by its Action. Declare it only
	// when the backend honours a dry run: a backend that ignores the request would
	// perform the change.
	PreviewDryRun PreviewMode = "dryRun"
)

// FollowWhere says which records of Follows.Types a read action follows. Empty
// declares no types to follow.
type FollowWhere string

const (
	// FollowEverywhere follows the records of the types in every scope of the connection.
	FollowEverywhere FollowWhere = "everywhere"
	// FollowTarget follows the records of the types in the scope of the action's target: the
	// scope of the instance an instance action names, or the query scope of the type target a
	// type action names.
	FollowTarget FollowWhere = "target"
	// FollowNamed follows the records of the types in the scope that the target's id names. The
	// id of the instance is the value of the scope dimension that Follows.Dimension names, so an
	// action on a namespace follows the records inside that namespace. It needs an instance
	// action, which has an id.
	FollowNamed FollowWhere = "named"
)

// MaxDeadlineSeconds is the longest execution deadline a descriptor can declare.
const MaxDeadlineSeconds = 21600

// The bounds of a follow declaration.
const (
	// MaxFollowTypes is the most types one Follows can name.
	MaxFollowTypes = 16
	// MinIntervalDefaultMs is the interval of an action that follows and declares none: one second.
	MinIntervalDefaultMs = 1000
	// MinIntervalFloorMs is the shortest interval a descriptor can declare. A host learns of a
	// change no faster than every 250 ms, so a shorter interval could not be kept.
	MinIntervalFloorMs = 250
	// MinIntervalCeilingMs is the longest interval a descriptor can declare: ten minutes.
	MinIntervalCeilingMs = 600000
)

// Confirmation describes a question shown before dispatch. Only the title and
// message interpolate {name}, and only for an instance action and for one that accepts
// chosen objects: there it is the name of the one object, or how many were chosen. A host
// on SDK v0.83.0 refuses an action that accepts objects and has {name}.
type Confirmation struct {
	Title   string `json:"title"`
	Message string `json:"message,omitempty"`
	Label   string `json:"label"`
}

// Presentation provides discovery hints, not permission to invoke an action.
// A nil hint leaves the surface's default in place. False explicitly opts out.
type Presentation struct {
	Primary bool  `json:"primary,omitempty"`
	Palette *bool `json:"palette,omitempty"`
	Agent   *bool `json:"agent,omitempty"`
	// AgentOnly offers the action to agents and to no person: a host leaves it, and its preview, out of every menu,
	// button, palette, batch and shortcut. It is no protection: a page of the plugin can still run it, and a person
	// still sees its runs. Use it for the finite form of an action that a person has as a stream. An action that no
	// agent is offered cannot be agent-only (see AgentEligible): on a connection or for the plugin it also sets Agent
	// to true, without which no agent is offered it. A plugin sends it only to a host that announced
	// resource/v2.FeatureActionAgentOnly; any other host offers the action to people too.
	AgentOnly bool `budget:"free-when-absent" json:"agentOnly,omitempty"`
}

// Availability is advisory availability for the UI. It never authorises: the conditions
// are a hint about the displayed instance, and the Provider arm asks the plugin about the
// person's own credential only so that a host can say why an action is not offered. The
// provider's own check at run time still decides, and an "allowed" answer never skips a
// confirmation. It holds conditions over the displayed record, a provider arm, or both.
type Availability struct {
	// Representation names the body format. Other representations are not evaluated.
	// It is required with When and absent without it.
	Representation string `json:"representation,omitempty"`
	// When holds 1 to 8 conditions; all must hold. It is empty only when Provider is
	// declared, and conditions need an instance action.
	When []Condition `json:"when,omitempty"`
	// Reason is shown when a condition does not hold, and when a host will not show the
	// provider's own text for a denial (1 to 200 bytes).
	Reason string `json:"reason"`
	// Provider declares that the plugin is asked whether the person's credential
	// allows the action. It is advisory: it narrows what a host offers, never widens it, and never authorises.
	// It cannot be combined with a ConnectionOwner, because an access request carries no delegation.
	Provider *ProviderAccess `json:"provider,omitempty"`
}

// ProviderAccess declares the provider arm of availability.
type ProviderAccess struct {
	// Operations are 1 to 8 opaque names of what the action will do, in the provider's
	// own vocabulary (a plugin-side IAM action, an API verb), each 1 to 128 bytes.
	Operations []string `json:"operations"`
}

// Condition tests one field in the displayed record body.
type Condition struct {
	// Field is an object path of 1 to 8 keys, each 1 to 128 bytes. No list indices.
	Field []string `json:"field"`
	Op    string   `json:"op"`
	// Value is required for equals and notEquals and absent for present and absent.
	// Timestamp is not supported in conditions.
	Value *Scalar `json:"value,omitempty"`
}

const (
	// ConditionEquals holds when a field exists and has the same kind and value.
	ConditionEquals = "equals"
	// ConditionNotEquals negates equals, including for a missing field.
	ConditionNotEquals = "notEquals"
	// ConditionPresent holds for an existing, non-null field.
	ConditionPresent = "present"
	// ConditionAbsent holds for a missing or null field.
	ConditionAbsent = "absent"
)

// Follows declares what the answer of a read action depends on, so that a host runs the action
// again when that changes and never on a timer. It names the target's own record, types of the
// plugin's catalog, or both: a change to any of them makes the answer stale. It declares
// something to follow, so an empty Follows is refused.
type Follows struct {
	// Self says the answer depends on the target's own record: a new revision of it makes the
	// answer stale. An instance action has such a record, and no other action does.
	Self bool `json:"self,omitempty"`
	// Types are the types of the plugin's catalog whose records the answer depends on: 1 to 16
	// type IDs of 1 to 256 bytes, each once. Where says which of their records. An action with
	// no connection (ScopePlugin) cannot name types.
	Types []string `json:"types,omitempty"`
	// Where says which records of Types the answer depends on. Types need it and nothing else
	// takes it.
	Where FollowWhere `json:"where,omitempty"`
	// Dimension is the scope dimension (1 to 128 bytes) that the id of the target is the value
	// of. FollowNamed needs it and nothing else takes it.
	Dimension string `json:"dimension,omitempty"`
}

// Descriptor declares an action in one catalog. IDs are unique within that
// catalog, not globally. Scope and Effect must be explicit.
type Descriptor struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	// Keywords are the words a search matches besides the label and the description: at most 8, each one
	// lowercase word of 1 to 32 characters, none twice. Nothing folds or trims them, so a keyword that is
	// not already in that form refuses the descriptor.
	Keywords  []string `budget:"free-when-absent" json:"keywords,omitempty"`
	Icon      string   `json:"icon"`
	Scope     Scope    `json:"scope"`
	Streaming bool     `json:"streaming"`
	Effect    Effect   `json:"effect"`
	// Nil schemas leave the corresponding lane undeclared, not validated.
	ParamsSchema *Schema `json:"paramsSchema,omitempty"`
	// OutputSchema covers the finite result and a complete event's Data.
	OutputSchema *Schema `json:"outputSchema,omitempty"`
	// Hidden hides the action from discovery without changing its effect or authority.
	Hidden bool `json:"hidden,omitempty"`
	// Group is a menu group ID of 1 to 64 lowercase letters, digits, or hyphens.
	Group string `json:"group,omitempty"`
	// Order sorts actions within the group in ascending order.
	Order        int32         `json:"order,omitempty"`
	Confirmation *Confirmation `json:"confirmation,omitempty"`
	Availability *Availability `json:"availability,omitempty"`
	Cancellation Cancellation  `json:"cancellation,omitempty"`
	// DeadlineSeconds is the execution deadline. Zero means 600 seconds.
	DeadlineSeconds uint32 `json:"deadlineSeconds,omitempty"`
	// ProgressSchema covers progress event Data and requires Streaming.
	ProgressSchema *Schema `json:"progressSchema,omitempty"`
	// Idempotent says repetition is safe as-is; it does not waive confirmation.
	Idempotent bool `json:"idempotent,omitempty"`
	// OpenWorld says the action reaches beyond its own connection or plugin.
	OpenWorld bool `json:"openWorld,omitempty"`
	// Keybinding suggests a chord. It does not activate a binding.
	// Use Mod, Control, Alt, Shift, Meta in that order, then a key, as in Mod+Shift+G.
	// Mod stands for Command on macOS and Control elsewhere; do not combine it with Control or Meta.
	Keybinding   string        `json:"keybinding,omitempty"`
	Presentation *Presentation `json:"presentation,omitempty"`
	Bulk         bool          `json:"bulk,omitempty"`
	// Preview declares that the plugin answers a dry run of this action. It needs a
	// finite action that writes: a read has nothing to preview and a stream cannot be
	// previewed. It is not permission to run the action.
	Preview PreviewMode `json:"preview,omitempty"`
	// FormState names a finite read action that the plugin declares with this one, of the same scope, without a
	// Confirmation and with no required input, whose result is a resourcev2.FormState: what a form of this action
	// shows as current. A host runs it when the form opens and, when the read declares Follows, again as that says,
	// never on a timer. A host that does not have the read shows no current value. Empty: none.
	FormState string `budget:"free-when-absent" json:"formState,omitempty"`
	// ReversedBy names the action of the same type and scope that ends the state that this one left: resume for suspend,
	// uncordon for cordon and for drain. It does not say that the run is undone. Only the action that opens a state names
	// one, and scale and edit have none. Both are writes, and the named one is offered to people: neither hidden nor
	// AgentOnly. A Controller refuses a registration that breaks this, and one from ResolveRegistration drops the member
	// of a named action that cannot be the opposite and keeps the action; an opposite that a list leaves out, by rights
	// or an optional part, leaves the member. A plugin sends it only to a host that announced
	// resource/v2.FeatureActionReversedBy.
	ReversedBy string `budget:"free-when-absent" json:"reversedBy,omitempty"`
	// Follows declares what the answer of a read action depends on. It needs a finite read action
	// without a Confirmation: a host runs it again without asking anyone. Nil declares nothing:
	// a host runs the action once, and again only when a person asks.
	Follows *Follows `json:"follows,omitempty"`
	// MinIntervalMs is the shortest time between two runs that Follows causes, in milliseconds.
	// Zero means 1000. A declared value is 250 to 600000, and needs Follows: an interval is not
	// a polling period, and nothing runs an action on a timer.
	MinIntervalMs uint32 `json:"minIntervalMs,omitempty"`
	// ConnectionOwner names the plugin that owns the connection borrowed by
	// a finite connection action without a preview.
	ConnectionOwner string `json:"connectionOwner,omitempty"`
	// Accepts makes the action one that runs on chosen objects of ConnectionOwner and is
	// planned: see Accepts. Nil: it is none.
	Accepts *Accepts `budget:"free-when-absent" json:"accepts,omitempty"`
}

// AgentEligible reports whether an action can be discovered by an agent. The
// transport lane, authorization, and consent still need independent checks.
func (d Descriptor) AgentEligible() bool {
	switch d.Effect {
	case EffectRead, EffectWrite, EffectDestructive:
		return !d.Hidden && d.ParamsSchema != nil &&
			(d.Presentation == nil || d.Presentation.Agent == nil || *d.Presentation.Agent)
	default:
		return false
	}
}

// PersonEligible reports whether a host offers an action to a person. It is false for a hidden one and for one that is
// for agents alone.
func (d Descriptor) PersonEligible() bool {
	return !d.Hidden && (d.Presentation == nil || !d.Presentation.AgentOnly)
}

// WithoutAgentOnly returns the descriptor without Presentation.AgentOnly: what a host that does not announce it is
// sent, and therefore what such a host pins a run to. The descriptor itself is not changed, and one that does not
// state it is returned as it is.
func (d Descriptor) WithoutAgentOnly() Descriptor {
	if d.Presentation == nil || !d.Presentation.AgentOnly {
		return d
	}
	p := *d.Presentation
	p.AgentOnly = false
	d.Presentation = &p
	if p == (Presentation{}) {
		d.Presentation = nil
	}
	return d
}

// WithoutReversedBy returns the descriptor without ReversedBy: what a host that does not announce it is sent, and
// therefore what such a host pins a run to. The descriptor itself is not changed.
func (d Descriptor) WithoutReversedBy() Descriptor {
	d.ReversedBy = ""
	return d
}

// MinInterval is the shortest time a host lets pass between two runs that Follows causes:
// MinIntervalMs, or one second when that is zero. It means nothing without Follows.
func (d Descriptor) MinInterval() time.Duration {
	if d.MinIntervalMs == 0 {
		return MinIntervalDefaultMs * time.Millisecond
	}
	return time.Duration(d.MinIntervalMs) * time.Millisecond
}

// Clone copies all mutable members of an admitted Descriptor. It preserves
// optional field presence, including explicit false presentation flags.
func (d Descriptor) Clone() Descriptor {
	d.Keywords = slices.Clone(d.Keywords)
	if d.ParamsSchema != nil {
		d.ParamsSchema = d.ParamsSchema.Clone().Ptr()
	}
	if d.OutputSchema != nil {
		d.OutputSchema = d.OutputSchema.Clone().Ptr()
	}
	if d.ProgressSchema != nil {
		d.ProgressSchema = d.ProgressSchema.Clone().Ptr()
	}
	d.Confirmation = cloneDescriptorMember(d.Confirmation)
	if d.Accepts != nil {
		a := *d.Accepts
		a.Types = slices.Clone(a.Types)
		d.Accepts = &a
	}
	if d.Follows != nil {
		f := *d.Follows
		f.Types = slices.Clone(f.Types)
		d.Follows = &f
	}
	if d.Presentation != nil {
		p := *d.Presentation
		p.Palette = cloneDescriptorMember(p.Palette)
		p.Agent = cloneDescriptorMember(p.Agent)
		d.Presentation = &p
	}
	if d.Availability != nil {
		a := *d.Availability
		a.When = slices.Clone(a.When)
		for i := range a.When {
			c := &a.When[i]
			c.Field = slices.Clone(c.Field)
			c.Value = cloneDescriptorMember(c.Value)
		}
		if a.Provider != nil {
			p := *a.Provider
			p.Operations = slices.Clone(p.Operations)
			a.Provider = &p
		}
		d.Availability = &a
	}
	return d
}

func cloneDescriptorMember[T any](value *T) *T {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}
