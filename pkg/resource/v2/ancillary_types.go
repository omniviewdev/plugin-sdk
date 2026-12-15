package resourcev2

import "time"

// ResourceGroup organizes opaque resource type IDs for presentation. Group
// membership does not add capabilities or change identity and authority.
type ResourceGroup struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Icon        string   `json:"icon"`
	Resources   []string `json:"resources"`
}

// ResourceDefinition supplies display columns without changing record bodies.
// Return stable column slices and nested metadata rather than mutable shared buffers.
type ResourceDefinition struct {
	ColumnDefs []ColumnDefinition `json:"columnDefs"`
}

// ColumnDefinition describes client-side display and extraction hints. Accessors
// are presentation expressions, not canonical addresses or server query predicates.
// Maps, ComponentParams, and ResourceLink remain mutable caller-visible metadata.
type ColumnDefinition struct {
	ID               string            `json:"id"`
	Header           string            `json:"header"`
	Accessors        string            `json:"accessor"`
	AccessorPriority string            `json:"accessorPriority,omitempty"`
	ColorMap         map[string]string `json:"colorMap,omitempty"`
	Color            string            `json:"color,omitempty"`
	Alignment        string            `json:"align,omitempty"`
	Hidden           bool              `json:"hidden,omitempty"`
	Width            int               `json:"width,omitempty"`
	Formatter        string            `json:"formatter,omitempty"`
	Component        string            `json:"component,omitempty"`
	ComponentParams  any               `json:"componentParams,omitempty"`
	ResourceLink     *ResourceLink     `json:"resourceLink,omitempty"`
	ValueMap         map[string]string `json:"valueMap,omitempty"`
}

// ResourceLink is a presentation extractor. Resolved identity is always a
// ResourceReference; access routes are supplied independently by the host.
type ResourceLink struct {
	// Type is a literal canonical type. Otherwise TypeAccessor and an explicit
	// TypeMap translate observed native values; the two selection forms conflict.
	Type           string            `json:"type,omitempty"`
	TypeAccessor   string            `json:"typeAccessor,omitempty"`
	TypeMap        map[string]string `json:"typeMap,omitempty"`
	IDAccessor     string            `json:"idAccessor"`
	ScopeAccessors []ScopeExtractor  `json:"scopeAccessors"`
	DisplayID      bool              `json:"displayId"`
}

// HealthStatus describes observed resource health, not connection readiness.
// Unknown is explicit uncertainty; the zero string is not a health observation.
type HealthStatus string

const (
	// HealthHealthy reports normal observed resource health.
	HealthHealthy HealthStatus = "healthy"
	// HealthDegraded reports impaired but not wholly failed resource health.
	HealthDegraded HealthStatus = "degraded"
	// HealthUnhealthy reports failed resource health.
	HealthUnhealthy HealthStatus = "unhealthy"
	// HealthPending reports health assessment or establishment still in progress.
	HealthPending HealthStatus = "pending"
	// HealthUnknown explicitly reports insufficient evidence to assess health.
	HealthUnknown HealthStatus = "unknown"
)

// EventSeverity classifies diagnostic events, not operation errors or watch state.
type EventSeverity string

const (
	// SeverityNormal marks informational resource events.
	SeverityNormal EventSeverity = "normal"
	// SeverityWarning marks resource events requiring attention.
	SeverityWarning EventSeverity = "warning"
	// SeverityError marks resource events reporting a failure.
	SeverityError EventSeverity = "error"
)

// HealthCondition retains a provider-defined condition type and status without
// interpreting native condition vocabularies. Optional nil times are unknown,
// not the zero instant. Reason and Message must be safe for public display.
type HealthCondition struct {
	Type               string     `json:"type"`
	Status             string     `json:"status"`
	Reason             string     `json:"reason,omitempty"`
	Message            string     `json:"message,omitempty"`
	LastProbeTime      *time.Time `json:"lastProbeTime,omitempty"`
	LastTransitionTime *time.Time `json:"lastTransitionTime,omitempty"`
}

// ResourceHealth is a health observation, independent of lifecycle registration
// and finite-operation support. Nil Since means no transition time was supplied;
// an empty Conditions slice does not establish healthy status.
type ResourceHealth struct {
	Status     HealthStatus      `json:"status"`
	Reason     string            `json:"reason,omitempty"`
	Message    string            `json:"message,omitempty"`
	Since      *time.Time        `json:"since,omitempty"`
	Conditions []HealthCondition `json:"conditions,omitempty"`
}

// ResourceEvent is a diagnostic observation, not advisory add/update/delete
// delivery or a continuity log. Count cannot be negative and LastSeen must not
// precede FirstSeen. Reason, Message, and Source must be safe for public display.
type ResourceEvent struct {
	Type      EventSeverity `json:"type"`
	Reason    string        `json:"reason"`
	Message   string        `json:"message"`
	Source    string        `json:"source,omitempty"`
	Count     int32         `json:"count,omitempty"`
	FirstSeen time.Time     `json:"firstSeen"`
	LastSeen  time.Time     `json:"lastSeen"`
}

// RelationshipType describes the semantic link; it does not authorize following
// that link or accessing its target. The vocabulary is closed: the core types
// below, and a plugin's own relation named <plugin>.<name>. Valid tells them
// from any other text, Symmetric and HolderDirection give each core type its sense.
type RelationshipType string

const (
	// RelOwns links an owner to an owned resource.
	RelOwns RelationshipType = "owns"
	// RelRunsOn links a workload to its execution resource.
	RelRunsOn RelationshipType = "runs_on"
	// RelUses links a consumer to a dependency.
	RelUses RelationshipType = "uses"
	// RelExposes links an exposing resource to the resource it makes accessible.
	RelExposes RelationshipType = "exposes"
	// RelManages links a manager to a managed resource.
	RelManages RelationshipType = "manages"
	// RelMemberOf links a member to its containing group.
	RelMemberOf RelationshipType = "member_of"
	// RelSelects links a selector to a matching resource.
	RelSelects RelationshipType = "selects"
	// RelSameResource links two resources that are one real thing seen twice. It is the only symmetric core type.
	RelSameResource RelationshipType = "same_resource"
	// RelBackedBy links a resource to the resource that supplies what it is made of, such as a volume to its disk.
	RelBackedBy RelationshipType = "backed_by"
	// RelAuthenticatesWith links a resource to the credential or identity it signs in with.
	RelAuthenticatesWith RelationshipType = "authenticates_with"
	// RelIssuedBy links a credential to the issuer that issued it.
	RelIssuedBy RelationshipType = "issued_by"
)

// EdgeDirection orients a relationship relative to the resource that states it:
// the source of a RelationshipDescriptor, or the observed object of a DerivedLink.
// The empty value is the explicit outgoing direction, not unknown direction.
type EdgeDirection string

const (
	// EdgeOutgoing places the source at the origin of the relationship.
	EdgeOutgoing EdgeDirection = ""
	// EdgeIncoming places the source at the destination of the relationship.
	EdgeIncoming EdgeDirection = "incoming"
	// EdgeSymmetric says the relationship has no origin and no destination. Only
	// RelSameResource is symmetric, and it takes no other direction.
	EdgeSymmetric EdgeDirection = "symmetric"
)

// ExtractorMethod names how a RelationshipExtractor reads link evidence from
// the body of its source resource. Any other value is refused.
type ExtractorMethod string

const (
	// MethodFieldPath reads the IDs of the targets from FieldPath.
	MethodFieldPath ExtractorMethod = "fieldPath"
	// MethodLabelSelector reads a plain label map from FieldPath, such as a
	// Service's spec.selector. An empty or absent map selects nothing.
	MethodLabelSelector ExtractorMethod = "labelSelector"
	// MethodLabelSelectorObject reads a LabelSelector object, {matchLabels,
	// matchExpressions}, from FieldPath, such as a NetworkPolicy's spec.podSelector.
	// An empty object selects every target in the declared target scope; an
	// absent one selects nothing.
	MethodLabelSelectorObject ExtractorMethod = "labelSelectorObject"
)

// RelationshipExtractor describes how native link evidence is found. Native
// labels and field values cannot supply target authority or replace host bindings.
type RelationshipExtractor struct {
	Method        ExtractorMethod   `json:"method"`
	FieldPath     string            `json:"fieldPath,omitempty"`
	LabelSelector map[string]string `json:"labelSelector,omitempty"`
}

// ScopeExtractor explicitly derives a target scope dimension from source data.
// TargetScope entries remain literal values; no accessor-string heuristics apply.
type ScopeExtractor struct {
	Dimension string `json:"dimension"`
	FieldPath string `json:"fieldPath"`
}

// RelationshipDescriptor combines observed-link extraction and presentation.
// It does not admit a target route, imply enumeration support, or prove that
// every possible link has been resolved.
type RelationshipDescriptor struct {
	Type         RelationshipType `json:"type"`
	TargetType   string           `json:"targetType"`
	Label        string           `json:"label"`
	InverseLabel string           `json:"inverseLabel,omitempty"`
	Cardinality  string           `json:"cardinality,omitempty"`
	// Direction says whether the source is the origin or the destination of the
	// relationship, or neither (EdgeSymmetric, RelSameResource alone). HeldBySource
	// says whether the source is also the end that records it.
	Direction EdgeDirection `json:"direction,omitempty"`
	// Nil Extractor leaves native resolution to the provider; it is not an
	// instruction for the host to scan for matching resources.
	Extractor *RelationshipExtractor `json:"extractor,omitempty"`
	// TargetScope contains literal dimensions; ScopeExtractors derive the rest.
	// A dimension must not occur in both or repeat within either collection.
	TargetScope     []ScopeEntry     `json:"targetScope"`
	ScopeExtractors []ScopeExtractor `json:"scopeExtractors"`
}

// RelationshipTarget carries independently bound target identity and access.
// Route must come from an explicit matching host binding, not source authority.
type RelationshipTarget struct {
	Reference   ResourceReference `json:"reference"`
	Route       AccessRoute       `json:"route"`
	DisplayName string            `json:"displayName,omitempty"`
}

// ResolvedRelationship returns concrete observed links under one descriptor.
// Empty Targets cannot stand in for unsupported resolution or a missing binding.
// Result slices and nested descriptor containers must remain stable for callers.
type ResolvedRelationship struct {
	Descriptor RelationshipDescriptor `json:"descriptor"`
	Targets    []RelationshipTarget   `json:"targets"`
}
