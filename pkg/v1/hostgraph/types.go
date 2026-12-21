package hostgraph

import (
	"encoding/json"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Handle is a resource of an answer, sealed for the plugin process that was told it. It is opaque: give it back as
// [Target.Handle] to name the resource again, and do nothing else with it. It is never equal to another handle, not
// even one of the same resource, and it stops opening when the plugin process restarts. A cursor is bound to the
// process in the same way.
type Handle string

// Target names a connection of the plugin and, for a read about one resource, the resource.
//
// Name a resource by its reference (Connection and Reference) or by a Handle from an earlier answer, and not both. A
// read about a connection alone (a find, a coverage, a catalog) leaves Reference and Handle out.
type Target struct {
	// PluginID is the plugin that serves the connection. Leave it empty for your own plugin, which is the only one a
	// plugin may read: the host refuses any other with FORBIDDEN.
	PluginID string `json:"pluginID,omitempty"`
	// Connection is the id of one of the plugin's connections.
	Connection string `json:"connection,omitempty"`
	// Reference names the resource, with the incarnation when it matters which object is meant.
	Reference *resourcev2.ResourceReference `json:"reference,omitempty"`
	// Handle names the resource that an earlier answer gave this handle for.
	Handle Handle `json:"handle,omitempty"`
}

// Resource is a resource of an answer.
type Resource struct {
	// PluginID is the plugin that serves the resource: the caller's own.
	PluginID string `json:"pluginID"`
	// Connection and Reference name the resource, as a Target does. The reference holds the incarnation of the object
	// where the package documentation says a host gives one: a node, a node change, a version and the link of a run
	// do (the link as the run recorded it), and the ends of an edge change and a match of a find name the address alone.
	Connection string                        `json:"connection"`
	Reference  *resourcev2.ResourceReference `json:"reference,omitempty"`
	// AddressKey is the key of the address of the resource: the value that a live record of the same resource
	// carries, which the SDK's [resourcev2.AddressKey] writes. Compare resources by it, never by a handle.
	AddressKey string `json:"addressKey"`
	// Handle names the resource again (see [Handle]). It is made afresh for every answer.
	Handle Handle `json:"handle,omitempty"`
}

// Target returns the reference form of the resource, for a request that names it again. It names the object, with its
// incarnation, only when the reference of the resource holds one: that of a match or of an edge change does not.
func (r Resource) Target() Target {
	return Target{PluginID: r.PluginID, Connection: r.Connection, Reference: r.Reference, Handle: ""}
}

// Cause is a bound that cut an answer.
type Cause string

// The bounds that cut an answer.
const (
	// CauseDepth means a resource at the deepest level has an edge to a resource the answer lacks.
	CauseDepth Cause = "depth"
	// CauseNodes means the cap on nodes withheld a node.
	CauseNodes Cause = "nodes"
	// CauseEdges means the cap on edges withheld an edge.
	CauseEdges Cause = "edges"
	// CauseFanOut means a resource had more edges in a direction than the history follows.
	CauseFanOut Cause = "fanOut"
	// CauseRows means the cap on rows or entries of the page was reached.
	CauseRows Cause = "rows"
	// CauseScan means the bound on the work of the read ended it before the answer was complete.
	CauseScan Cause = "scan"
)

// Truncation says whether a bound cut an answer, and which. An answer that is not truncated is the complete one.
type Truncation struct {
	Truncated bool    `json:"truncated"`
	Causes    []Cause `json:"causes,omitempty"`
}

// SkipReason says why a read did not read a connection it was asked to.
type SkipReason string

// The reasons a connection is skipped.
const (
	// SkipNotConnected means the host does not have the connection open.
	SkipNotConnected SkipReason = "notConnected"
	// SkipNotObserved means the connection is open and what was asked of it is not being read just now: ask again.
	SkipNotObserved SkipReason = "notObserved"
	// SkipNeverRecorded means nothing was recorded of what was asked of the connection.
	SkipNeverRecorded SkipReason = "neverRecorded"
	// SkipNotPermitted means the plugin may not read the connection.
	SkipNotPermitted SkipReason = "notPermitted"
	// SkipCapped means the read reached the most connections or populations it covers before it came to the connection.
	SkipCapped SkipReason = "capped"
)

// Skipped is a connection a read did not read, and why: an answer is never to be taken for the whole of what the
// plugin may read when a connection is skipped.
type Skipped struct {
	Plugin     string     `json:"plugin"`
	Connection string     `json:"connection"`
	Reason     SkipReason `json:"reason"`
}

// Population is the resources of one type in one scope of one connection.
type Population struct {
	Connection string `json:"connection"`
	Type       string `json:"type"`
	// Scope is the canonical text of the identity dimensions of the population, empty for every scope of the type.
	Scope string `json:"scope"`
}

// UnreadReason says why a type that can hold a relationship is not read.
type UnreadReason string

// The reasons a type is not read.
const (
	// UnreadPending means the type is not read yet, or not just now: ask again.
	UnreadPending UnreadReason = "pending"
	// UnreadRefused means the plugin refused to list the type for the connection: asking again does not help.
	UnreadRefused UnreadReason = "refused"
)

// Unread is a type of a connection that can hold a relationship into the resource of a neighbourhood and is not
// read, and why. What such a type holds of the resource is missing from the answer.
type Unread struct {
	Connection string       `json:"connection"`
	Type       string       `json:"type"`
	Reason     UnreadReason `json:"reason"`
}

// Coverage tells how far to trust an answer: an answer that lacks what you expect can be empty because nothing was
// there, or because nobody was looking.
type Coverage struct {
	// Partial is true when the answer depends on populations that were not observed at the instant of the read, or
	// throughout its window.
	Partial bool `json:"partial"`
	// Unobserved lists those populations, at most [MaxUnobserved] of them.
	Unobserved []Population `json:"unobserved,omitempty"`
	// UnobservedTotal is the number of populations not observed, before the cap on Unobserved.
	UnobservedTotal int `json:"unobservedTotal"`
	// HistoryStart is the earliest instant from which the history answers for what the read depends on.
	HistoryStart time.Time `json:"historyStart,omitzero"`
	// BeforeHistoryStart is true when the instant or the window of the read reaches before HistoryStart, so that the
	// answer covers only the part from it on.
	BeforeHistoryStart bool `json:"beforeHistoryStart"`
	// Skipped lists the connections the read reached for and did not read, each with why.
	Skipped []Skipped `json:"skipped,omitempty"`
	// Unread lists the types that can hold the relationships a neighbourhood asked for and that the connection is not
	// reading, each with why.
	Unread []Unread `json:"unread,omitempty"`
}

// Page is what every answer that pages or says how far to trust it carries.
type Page struct {
	// Next is the cursor of the next page, empty when this is the last. Like a handle, it is bound to the plugin process
	// that was given it.
	Next       string     `json:"next,omitempty"`
	Coverage   Coverage   `json:"coverage"`
	Truncation Truncation `json:"truncation"`
	// Settled is the instant up to which the answer is complete, and the zero time when the history cannot say.
	Settled time.Time `json:"settled,omitzero"`
}

// Count is a number the history counted. N is exact unless AtLeast is set: then a bound stopped the count and there
// are N or more. There is no other word for a number the history did not reach, and never "about".
type Count struct {
	N       int  `json:"n"`
	AtLeast bool `json:"atLeast,omitempty"`
}

// NodeState says how a resource stands now, compared with the state that was returned of it. It is the state now,
// and not the state at the instant of a read: a resource that a read of an earlier instant returned, and that was
// removed since, is [NodeRemoved] in that answer.
type NodeState string

// The states of a node.
const (
	// NodeLive means the resource exists now, as the object that state is of.
	NodeLive NodeState = "live"
	// NodeHistorical means the name of the resource exists now as another object.
	NodeHistorical NodeState = "historical"
	// NodeRemoved means the resource does not exist now.
	NodeRemoved NodeState = "removed"
)

// Sense says which way a relationship reads between the two ends of an edge, as the history stored it.
type Sense string

// The senses of a relationship.
const (
	// SenseForward means the relationship reads from the end that held the edge to the other: "uses".
	SenseForward Sense = "forward"
	// SenseInverse means it reads from the other end to the one that held the edge: "owns", which the owned resource
	// holds. An edge of this sense is returned with its ends swapped, so that it reads from Source to Target.
	SenseInverse Sense = "inverse"
	// SenseSymmetric means it reads both ways: "peers".
	SenseSymmetric Sense = "symmetric"
)

// Origin says where an edge came from.
type Origin string

// The origins of an edge a plugin reads.
const (
	// OriginStored means a resource declared the edge, and the history recorded it.
	OriginStored Origin = "stored"
	// OriginLive means a walk of the connection read the edge as it is now: the history holds nothing of the
	// connection (recording is off for it), so the edge is not one it recorded. The host reads nothing live for the
	// backend of a plugin: a connection that has no recording answers UNAVAILABLE, so every edge a plugin reads is
	// [OriginStored]. The word stays in the vocabulary of the wire, for a host that admits live walks to a plugin later.
	OriginLive Origin = "live"
)

// Node is one resource of a neighbourhood, a path or an explanation.
type Node struct {
	Resource Resource `json:"resource"`
	// Depth is the distance from the resource that was asked about, in edges followed in the sense of their
	// relationships: zero for it, negative for the resources reached by Up, positive for the ones reached by Down.
	Depth int `json:"depth"`
	// State says how the resource stands now, whatever instant was read (see [NodeState]).
	State NodeState `json:"state"`
	// Unresolved is true when the history holds no state of the resource at the instant that was read, and the resource
	// is in the answer only because a relationship names it.
	Unresolved bool `json:"unresolved,omitempty"`
	// Attributes is the JSON object of the recorded facts that the request named, as they were recorded: a fact that
	// the resource does not hold is absent, never a null. It is empty when the request named none.
	Attributes json.RawMessage `json:"attributes,omitempty"`
}

// Edge is a relationship between two nodes. It reads from Source to Target in the sense Type has, whichever end the
// history stored it on: for "owns", Source is the owner. The edges of an answer have no order of their own, except in a
// [Path] and an [Explanation], which list them in the order of the chain.
type Edge struct {
	// Source and Target are positions in the nodes of the answer.
	Source int `json:"source"`
	Target int `json:"target"`
	// Type is the relationship under which the edge was recorded.
	Type  string `json:"type"`
	Label string `json:"label,omitempty"`
	// Sense is the sense the history stored the edge with.
	Sense  Sense  `json:"sense"`
	Origin Origin `json:"origin"`
	// From is the instant the edge began, and To the instant it ended, the zero time while it is current.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
}

// CountDirection says which way a walk went to reach the resources of a count.
type CountDirection string

// The directions of a count.
const (
	// CountDown means the walk followed the relationship from the resource it reads from to the one it reads to.
	CountDown CountDirection = "down"
	// CountUp means the walk followed the relationship against its sense.
	CountUp CountDirection = "up"
)

// RelationshipCount is the resources of one type that a walk reached by one relationship, in one direction. A
// resource is counted once, by the last step of the shortest walk to it, and down wins a tie with up.
type RelationshipCount struct {
	Relationship string         `json:"relationship"`
	Sense        Sense          `json:"sense"`
	Direction    CountDirection `json:"direction"`
	// Type is the resource type of the far end.
	Type  string `json:"type"`
	Count Count  `json:"count"`
}

// AttributeCount is the resources that a count reached which hold one value of a recorded fact. Value is the JSON of
// the fact as it was recorded, and is not rewritten: 1 and 1.0 are two values. It is empty on the entry that counts the
// resources that hold no such fact.
type AttributeCount struct {
	Value json.RawMessage `json:"value,omitempty"`
	Count Count           `json:"count"`
}

// CountReason says why a type of a connection has no count.
type CountReason string

// The reasons a type has no count. None of them is a zero.
const (
	// CountPending means the connection does not read the type yet, or not just now: ask again.
	CountPending CountReason = "pending"
	// CountRefused means the plugin refused to list the type for the connection: asking again does not help.
	CountRefused CountReason = "refused"
	// CountNeverRecorded means nothing was recorded of the type in the scope that was asked, for the connection.
	CountNeverRecorded CountReason = "neverRecorded"
	// CountNotCounted means the host cannot prove that the plugin may read every member of the populations it would
	// count, so it counts none.
	CountNotCounted CountReason = "notCounted"
)

// Counts is the first hop around a resource, counted and never listed: the resources one relationship away, whatever
// depth the walk of the answer reached and however many nodes it held. It counts the relationships that resources
// declare.
type Counts struct {
	// Total is how many distinct resources the first hop reaches, the resource itself not counted.
	Total *Count `json:"total,omitempty"`
	// ByRelationship partitions Total by relationship, direction and far type, in the order the history first met them.
	ByRelationship []RelationshipCount `json:"byRelationship,omitempty"`
	// ByAttribute partitions Total by the value of the fact the request named in CountBy.
	ByAttribute []AttributeCount `json:"byAttribute,omitempty"`
	// Reason says why there is no count, and is empty when there is one.
	Reason CountReason `json:"reason,omitempty"`
}

// Unit names a population of a connection: the resources of one type in one scope.
type Unit struct {
	Type string `json:"type"`
	// Scope is the identity dimensions of the resources, as their addresses have them. Empty means every scope of the
	// type.
	Scope []resourcev2.ScopeEntry `json:"scope,omitempty"`
}

// ChangeKind says what happened to a resource or an edge.
type ChangeKind string

// The kinds of change.
const (
	// ChangeAdded means it began to exist in the window.
	ChangeAdded ChangeKind = "added"
	// ChangeRemoved means it stopped existing in the window.
	ChangeRemoved ChangeKind = "removed"
	// ChangeModified means a resource changed in the window.
	ChangeModified ChangeKind = "modified"
)

// NodeChange is a change of one resource, without its labels and attributes.
type NodeChange struct {
	Kind ChangeKind `json:"kind"`
	At   time.Time  `json:"at,omitzero"`
	// AtGap is the start of the gap in which the change lies, and the zero time when it was seen as it happened: the
	// host noticed the change only at the first complete listing after a period in which the population was not
	// observed, and it happened after AtGap and no later than At.
	AtGap    time.Time `json:"atGap,omitzero"`
	Resource Resource  `json:"resource"`
	// Depth is how far the resource is from the root of the read, as [Node.Depth] says it of a node. It is zero in
	// the changes of a read of populations, which has no root. A read that follows the neighbourhood at two instants (a
	// window of changes, and a diff) gives a resource the shorter of the two distances, and one that only the earlier
	// instant reaches, because it was removed since, the distance it had there.
	Depth int `json:"depth"`
}

// EdgeChange is a change of one relationship. Like [Edge], it reads from Source to Target in the sense Type has.
// Source and Target name the two resources by their addresses alone: they carry no incarnation.
type EdgeChange struct {
	Kind   ChangeKind `json:"kind"`
	At     time.Time  `json:"at,omitzero"`
	AtGap  time.Time  `json:"atGap,omitzero"`
	Source Resource   `json:"source"`
	Target Resource   `json:"target"`
	Type   string     `json:"type"`
	Label  string     `json:"label,omitempty"`
	Sense  Sense      `json:"sense"`
	Origin Origin     `json:"origin"`
	// Depth is the distance of the nearer of the two ends of the edge, with the sign of that end.
	Depth int `json:"depth"`
}

// RunLink is a resource that an action run touched.
type RunLink struct {
	Resource Resource `json:"resource"`
	// Role is "target", the resource the run was meant for, or "affected", evidence that the run changed it.
	Role string `json:"role"`
	// Disposition is "accepted" or "uncertain" for an affected resource, and empty for a target.
	Disposition string `json:"disposition,omitempty"`
}

// RunChange is an action run that touched resources a read follows: the second kind of change, in the order of the
// time the run was recorded. The host tells a plugin the run and the resources it touched, and nothing of who made it
// or with which parameters.
type RunChange struct {
	// RunID names the run as a row of a list. It is a name of the host's: it is not the id of a record of the host's
	// activity list and cannot be used to look one up.
	RunID     string `json:"runID"`
	ActionID  string `json:"actionID"`
	ActorKind string `json:"actorKind"`
	// Started and Finished are the instants of the run.
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	Outcome  string    `json:"outcome"`
	// Incomplete says the run did not report every resource it touched.
	Incomplete bool `json:"incomplete,omitempty"`
	// Links are the resources of the read that the run touched, at most 32: a run that touched more says so in the
	// truncation of the answer.
	Links []RunLink `json:"links,omitempty"`
}

// ChangeRun is an action run in the window of a read of changes, and the instant the history recorded it at, in the
// clock that the changes are stamped with, so that it can be set beside the changes of the same page.
type ChangeRun struct {
	RunChange
	At time.Time `json:"at,omitzero"`
}
