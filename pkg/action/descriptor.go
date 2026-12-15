// Package action defines the shared descriptor and event contract for plugin actions.
package action

import "slices"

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

// MaxDeadlineSeconds is the longest execution deadline a descriptor can declare.
const MaxDeadlineSeconds = 21600

// Confirmation describes a question shown before dispatch. Only the title and
// message interpolate {name}, and only for an instance action.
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
}

// Availability is a hint about the displayed instance, not an access check.
type Availability struct {
	// Representation names the body format. Other representations are not evaluated.
	Representation string `json:"representation"`
	// When holds 1 to 8 conditions; all must hold.
	When []Condition `json:"when"`
	// Reason is shown when a condition does not hold (1 to 200 bytes).
	Reason string `json:"reason"`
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

// Descriptor declares an action in one catalog. IDs are unique within that
// catalog, not globally. Scope and Effect must be explicit.
type Descriptor struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Scope       Scope  `json:"scope"`
	Streaming   bool   `json:"streaming"`
	Effect      Effect `json:"effect"`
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
	// ConnectionOwner names the owner of a delegated tools connection. Resource actions cannot set it.
	ConnectionOwner string `json:"connectionOwner,omitempty"`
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

// Clone copies all mutable members of an admitted Descriptor. It preserves
// optional field presence, including explicit false presentation flags.
func (d Descriptor) Clone() Descriptor {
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
