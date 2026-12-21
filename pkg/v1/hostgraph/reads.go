package hostgraph

import (
	"encoding/json"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// UnavailableReason says why the history cannot be served.
type UnavailableReason string

// The reasons the history cannot be served.
const (
	// ReasonOff means recording is off for what the call is about: the person has not turned it on.
	ReasonOff UnavailableReason = "off"
	// ReasonFile means the history file cannot be used.
	ReasonFile UnavailableReason = "file"
	// ReasonNotInBuild means this build of the host does not include a graph history.
	ReasonNotInBuild UnavailableReason = "notInBuild"
)

// InfoRequest asks whether the history can be served. A request that names no connection asks about the history as a
// whole, and one that names a connection also asks whether recording is on for it.
type InfoRequest struct {
	// PluginID is empty for your own plugin.
	PluginID   string `json:"pluginID,omitempty"`
	Connection string `json:"connection,omitempty"`
}

// Info is what a plugin learns before it asks for any history. An unavailable history is an answer, not an error.
type Info struct {
	// Available is true when the history can be read for what the request names. When it is false, Reason says why and
	// no other field is set.
	Available bool              `json:"available"`
	Reason    UnavailableReason `json:"reason,omitempty"`
	// Version names the implementation and the layout of what it keeps.
	Version string `json:"version,omitempty"`
	// HistoryStart is the earliest instant the history answers for the connection the request names, and the zero time
	// when the request names none or nothing has been recorded for it.
	HistoryStart time.Time `json:"historyStart,omitzero"`
	// Promptness is how soon the history commits what the host reports: "live" or "economy", and empty when it does not
	// say.
	Promptness string `json:"promptness,omitempty"`
	// Skipped lists every connection the request asked for that was not read, each with why.
	Skipped []Skipped `json:"skipped,omitempty"`
}

// NeighbourhoodRequest asks for the resources around one resource.
type NeighbourhoodRequest struct {
	// Target names the connection and the resource. The resource is required.
	Target Target `json:"target"`
	// At is the instant to read, and now when it is the zero time.
	At time.Time `json:"at,omitzero"`
	// Up and Down are how far to follow the edges around the resource, from zero to [MaxNeighbourhoodDepth]. Each
	// edge is followed in the sense of its relationship: Down follows it from the resource it reads from to the one it
	// reads to, and Up the other way.
	Up   int `json:"up,omitempty"`
	Down int `json:"down,omitempty"`
	// Relationships limits the edges followed. Empty follows every relationship.
	Relationships []string `json:"relationships,omitempty"`
	// Attributes names the recorded facts to return on each node, at most [MaxAttributeNames] of them. Empty asks for
	// none.
	Attributes []string `json:"attributes,omitempty"`
	// Counts asks for the first hop around the resource to be counted (see [Counts]): not cut by the nodes the answer
	// holds or by the depth of the walk.
	Counts bool `json:"counts,omitempty"`
	// CountBy also counts the resources of the first hop by the value of this recorded fact. It needs Counts.
	CountBy string `json:"countBy,omitempty"`
	// MaxNodes is the most nodes the answer holds, the resource included: [MaxNeighbourhoodNodes] when zero.
	MaxNodes int `json:"maxNodes,omitempty"`
}

// Neighbourhood is the resources around one resource and the edges between them. The first node is the resource that
// was asked about. The edges have no order: an edge names the two nodes it joins by their positions in Nodes, so read
// it by those nodes.
type Neighbourhood struct {
	Page
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	// Counts is the first hop around the resource, counted, when the request asked for it.
	Counts *Counts `json:"counts,omitempty"`
}

// HistoryRequest asks for the versions of one resource, newest first.
type HistoryRequest struct {
	// Target names the connection and the resource.
	Target Target `json:"target"`
	// From is the earliest instant, inclusive, and the zero time for the start of the history. To is the end,
	// exclusive, and the zero time for now.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// Attributes limits every version to these recorded facts, at most [MaxAttributeNames] of them. Empty keeps every
	// recorded fact. A count takes none.
	Attributes []string `json:"attributes,omitempty"`
	// Count asks how many versions the resource has in the window instead of the versions. A count has no page.
	Count bool `json:"count,omitempty"`
	// Limit is the page size: [DefaultHistoryVersions] when zero, at most [MaxHistoryVersions].
	Limit int `json:"limit,omitempty"`
	// Cursor continues an answer: the Next of the page before it.
	Cursor string `json:"cursor,omitempty"`
}

// EndReason says why a version ended. A version that is still current has none.
type EndReason string

// The reasons a version ends.
const (
	// EndChanged means a newer version replaced it.
	EndChanged EndReason = "changed"
	// EndRemoved means the source reported the resource gone.
	EndRemoved EndReason = "removed"
	// EndRecreated means the same name came back as another object.
	EndRecreated EndReason = "recreated"
	// EndAbsent means an exhaustive listing no longer named it.
	EndAbsent EndReason = "absent"
	// EndUnknown means the version ended for a reason this SDK does not know.
	EndUnknown EndReason = "unknown"
)

// ResourceVersion is one state of a resource, over the interval in which it was current.
type ResourceVersion struct {
	// From is the instant the version began, as the history noticed it. FromGap says of From what AtGap of a change
	// says of At.
	From    time.Time `json:"from,omitzero"`
	FromGap time.Time `json:"fromGap,omitzero"`
	// To is the instant it ended, the zero time while it is current. ToGap says of To what FromGap says of From.
	To    time.Time `json:"to,omitzero"`
	ToGap time.Time `json:"toGap,omitzero"`
	// Incarnation is the plugin's identifier of the object, empty when none was given.
	Incarnation string `json:"incarnation,omitempty"`
	// Labels are the labels of the version whose values the history holds.
	Labels map[string]string `json:"labels,omitempty"`
	// WithheldLabels are the keys of the labels the resource carried in this version and whose values the history does
	// not hold.
	WithheldLabels []string `json:"withheldLabels,omitempty"`
	// Attributes is the recorded projection of the version, a JSON object, or empty for none.
	Attributes json.RawMessage `json:"attributes,omitempty"`
	// EndReason says why the version ended. It is empty while current and [EndUnknown] for an unknown ending.
	EndReason EndReason `json:"endReason,omitempty"`
	// SourceRevision is the plugin's revision of the version, evidence only.
	SourceRevision string `json:"sourceRevision,omitempty"`
	// EventTime and EndEventTime are the plugin's own times for the change that began and ended the version, evidence
	// only.
	EventTime    time.Time `json:"eventTime,omitzero"`
	EndEventTime time.Time `json:"endEventTime,omitzero"`
}

// HistoryResult is a page of the versions of one resource, newest first.
type HistoryResult struct {
	Page
	Versions []ResourceVersion `json:"versions"`
	// Count is the number of versions of a request that counts. It is nil in every other answer.
	Count *Count `json:"count,omitempty"`
}

// WatchConnection names a connection of the plugin, and may narrow it to some of its resource types and to some of
// their scopes. Each type counts as a connection against [MaxWatchTargets]. Only recorded populations produce
// changes for a plugin; check [Service.Info] and [Service.Coverage] before watching.
type WatchConnection struct {
	// PluginID is empty for your own plugin.
	PluginID   string   `json:"pluginID,omitempty"`
	Connection string   `json:"connection"`
	Types      []string `json:"types,omitempty"`
	// Scope narrows what is followed of the connection to the populations of the scope, as the scope of a resource read
	// selects them. An empty scope follows every scope.
	Scope resourcev2.QueryScope `json:"scope,omitempty"`
}

// ChangesRequest asks what changed in a window: among one resource and its neighbours, when Target names a resource,
// and otherwise in the populations of Connections.
type ChangesRequest struct {
	// Target names the connection and the resource of a read of one resource's neighbourhood. A read of populations
	// leaves it out, with Up, Down and Relationships.
	Target Target `json:"target"`
	// Up and Down are how far to follow the edges around the resource, as a neighbourhood follows them. Zero and zero
	// is the resource alone.
	Up   int `json:"up,omitempty"`
	Down int `json:"down,omitempty"`
	// Relationships limits the edges followed. Empty follows every relationship.
	Relationships []string `json:"relationships,omitempty"`
	// Connections are the connections of a read of populations, each narrowed to some of its types when it names any.
	// A read of populations that names none reads every connection the plugin may read.
	Connections []WatchConnection `json:"connections,omitempty"`
	// From is the start of the window, exclusive, and To its end, inclusive. The zero To means now.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// Runs includes action runs that touched the resources of the read. Off by default.
	Runs bool `json:"runs,omitempty"`
	// Limit is the page size: [DefaultChangeEntries] when zero, at most [MaxChangeEntries].
	Limit int `json:"limit,omitempty"`
	// Cursor continues an answer: the Next of the page before it.
	Cursor string `json:"cursor,omitempty"`
}

// Changes is a page of changes in order of time. The entries of one page come before every entry of the page after,
// so the pages of a window, read to the last, hold each entry once and in order. At one instant the changes of
// resources come first, then the changes of relationships, then the runs. The changes of one kind that share an
// instant have no order among themselves: do not rely on the one a host lists them in. A diff answers with the same
// type, and its Next is always empty.
type Changes struct {
	Page
	Nodes []NodeChange `json:"nodes"`
	Edges []EdgeChange `json:"edges"`
	// Runs are the action runs that touched the resources the changes are of, each at the instant the history
	// recorded it. They are included only on request.
	Runs []ChangeRun `json:"runs,omitempty"`
	// RunTruncation reports cuts of the runs or their links, separately from the changes.
	RunTruncation *Truncation `json:"runTruncation,omitempty"`
}

// DiffRequest asks what differs between the state of one resource and its neighbours at one instant and their state
// at a later one.
type DiffRequest struct {
	// Target names the connection and the resource. The resource is required.
	Target Target `json:"target"`
	// Up and Down are how far to follow the edges around the resource, as a neighbourhood follows them.
	Up   int `json:"up,omitempty"`
	Down int `json:"down,omitempty"`
	// Relationships limits the edges followed. Empty follows every relationship.
	Relationships []string `json:"relationships,omitempty"`
	// From is the earlier instant, and is required. To is the later, and now when it is the zero time. From is before
	// To.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// Runs includes action runs that touched the resource or a neighbour. Off by default.
	Runs bool `json:"runs,omitempty"`
}

// FindKey is a key a find looks for: the kind of the value, the value before normalization, and the relationship of a
// reference. Without a relationship it matches the resources that hold the value, and with one it matches the
// resources that refer to it under that relationship.
type FindKey struct {
	Kind         string `json:"kind"`
	Value        string `json:"value"`
	Relationship string `json:"relationship,omitempty"`
}

// FindCount asks a find to count the resources of some types instead of listing them: one row for each connection and
// type (see [CountRow]), in the scope the request names.
type FindCount struct {
	// Types are the resource types to count, from one to [MaxCountTypes] of them.
	Types []string `json:"types"`
}

// FindRequest asks which resources have a name that begins with a prefix, as of an instant or now. A request that
// names labels, a key, an identifier or a name asks for the resources that match every filter it names, in every type
// the plugin reads, or in the one type it names.
type FindRequest struct {
	// Target names the connection. A connection is required, and a resource is not allowed.
	Target Target `json:"target"`
	// Type is the resource type token of the plugin's catalog. It is required unless the request names labels, a key,
	// an identifier or a name.
	Type string `json:"type,omitempty"`
	// Scope is the identity dimensions of the resources, as their addresses have them. Empty means every scope of the
	// type that the plugin may read.
	Scope []resourcev2.ScopeEntry `json:"scope,omitempty"`
	// Prefix is what the name of a resource begins with, byte for byte: no wildcard and no folding of case.
	Prefix string `json:"prefix,omitempty"`
	// At is the instant to read, and now when it is the zero time.
	At time.Time `json:"at,omitzero"`
	// Limit is the page size: [DefaultFindResults] when zero, at most [MaxFindResults].
	Limit int `json:"limit,omitempty"`
	// Cursor continues an answer: the Next of the page before it.
	Cursor string `json:"cursor,omitempty"`
	// IncludeRemoved asks for the resources that were removed before the instant as well, each as its last state. A
	// page may then be short, or empty, and have a cursor: follow the cursor until it is empty.
	IncludeRemoved bool `json:"includeRemoved,omitempty"`
	// Name matches the resources that have exactly this name, the identifier of the resource inside its type and
	// scope.
	Name string `json:"name,omitempty"`
	// Labels matches the resources that carry every one of these labels with the value given, at most [MaxFindLabels]
	// of them, among the labels whose values the history holds.
	Labels map[string]string `json:"labels,omitempty"`
	// Key matches the resources that hold this key, or that refer to its value under its relationship.
	Key *FindKey `json:"key,omitempty"`
	// Identifier finds the holders of a value in every kind of key that recognizes it. It takes a type, a scope or a
	// prefix, and no name, labels, key, count or cursor, and its answer is one page.
	Identifier string `json:"identifier,omitempty"`
	// Attributes names the recorded facts to return on each match, at most [MaxAttributeNames] of them.
	Attributes []string `json:"attributes,omitempty"`
	// Count asks for the resources of some types to be counted instead of listed: the request then names the scope and
	// the instant, and nothing else.
	Count *FindCount `json:"count,omitempty"`
}

// Match is one resource of a find. It names the resource by its address alone, and carries no incarnation: to read the
// runs of the matched resource, take its incarnation from a node, a version or a node change.
type Match struct {
	Resource Resource `json:"resource"`
	// State says whether the resource exists now, compared with the state that was returned of it.
	State NodeState `json:"state"`
	// Removed is true when the resource did not exist at the instant that was read. Only a find that asked for the
	// removed resources has such a match.
	Removed bool `json:"removed,omitempty"`
	// RemovedAt is when the last state of a removed resource ended. RemovedGap says of it what AtGap of a change says
	// of At.
	RemovedAt  time.Time `json:"removedAt,omitzero"`
	RemovedGap time.Time `json:"removedGap,omitzero"`
	// Attributes is the JSON object of the recorded facts that the request named. It is empty when it named none.
	Attributes json.RawMessage `json:"attributes,omitempty"`
}

// CountRow is how many resources of one type one connection reads, in the scope a find asked for. A type that the
// connection cannot list is not counted as zero: its row names the reason and holds no count.
type CountRow struct {
	Plugin     string `json:"plugin"`
	Connection string `json:"connection"`
	Type       string `json:"type"`
	// Count is nil when Reason says why there is none. When the type is read and nothing of it is live in the scope,
	// it is an exact zero.
	Count  *Count      `json:"count,omitempty"`
	Reason CountReason `json:"reason,omitempty"`
}

// Matches is a page of the resources a find matched, in ascending order of scope and then name, byte for byte.
type Matches struct {
	Page
	Matches []Match `json:"matches"`
	// Counts is one row for each connection and type that a find that counts was asked for. It is empty for every
	// other answer.
	Counts []CountRow `json:"counts,omitempty"`
}

// PathDirection says which way a path may cross the relationships it follows.
type PathDirection string

// The directions of a path.
const (
	// PathDown crosses each relationship in the sense it reads in: a path from an owner reaches what it owns, and a
	// path
	// from what is owned does not reach its owner. A relationship of the symmetric sense is crossed from either end.
	PathDown PathDirection = "down"
	// PathAny crosses a relationship either way, so that two resources are joined when they are related at all.
	PathAny PathDirection = "any"
)

// PathRequest asks for the shortest chain of relationships between two resources: the fewest relationships that lead
// from one to the other, as of an instant or now.
type PathRequest struct {
	// From and To name the two resources, each by a target that names a connection and the resource. The two are read
	// through one connection. Each end may leave the plugin out or name the plugin's own, whatever the other does: the
	// host takes the two for one plugin, and refuses the end that names any other with FORBIDDEN.
	From Target `json:"from"`
	To   Target `json:"to"`
	// Direction says whether the path may cross a relationship against its sense. It is required.
	Direction PathDirection `json:"direction"`
	// At is the instant to read, and now when it is the zero time.
	At time.Time `json:"at,omitzero"`
	// Hops is the most relationships the path crosses, from zero to [MaxPathHops]: [MaxPathHops] when zero.
	Hops int `json:"hops,omitempty"`
	// Relationships limits the edges crossed. Empty crosses every relationship.
	Relationships []string `json:"relationships,omitempty"`
}

// Path is the shortest chain of relationships between two resources, or the news that the search found none.
type Path struct {
	Page
	// Found is true when a chain of at most the hops that were asked for joins the two. A chain that is not found is
	// not shown not to exist unless the truncation of the answer is empty.
	Found bool `json:"found"`
	// Nodes are the resources of the chain, the first resource first and the last resource last: each node's depth is
	// the number of edges crossed to reach it.
	Nodes []Node `json:"nodes"`
	// Edges are the relationships crossed: Edges[i] joins Nodes[i] and Nodes[i+1], and reads from its source to its
	// target in the sense of its relationship, whichever way the path crossed it.
	Edges []Edge `json:"edges"`
}

// ExplainReason says why two resources are not shown to be related.
type ExplainReason string

// The reasons that two resources are not shown to be related.
const (
	// ExplainOutOfReach means that one of the two is not read: the plugin may not read it, or nothing of it was ever
	// recorded. The two are told alike, so that the answer says nothing of what exists beyond what the plugin reads.
	ExplainOutOfReach ExplainReason = "outOfReach"
	// ExplainNotRecorded means that the history cannot say: a population that the answer rests on was not observed at
	// the instant, or the instant lies before the history of one, or the connection is not reading the type of one.
	ExplainNotRecorded ExplainReason = "notRecorded"
	// ExplainUnrelated means that both were recorded and observed, and no chain of the relationships that resources
	// declared joins them within the hops that were asked for.
	ExplainUnrelated ExplainReason = "unrelated"
)

// ExplainRequest asks whether two resources are related, and how.
type ExplainRequest struct {
	// From and To name two resources of one connection. A chain is crossed either way. Each end may leave the plugin
	// out or name the plugin's own, whatever the other does: the host takes the two for one plugin, and refuses the end
	// that names any other with FORBIDDEN.
	From Target `json:"from"`
	To   Target `json:"to"`
	// At is the instant to read, and now when it is the zero time.
	At time.Time `json:"at,omitzero"`
	// Hops is how many relationships the chain may cross, from zero to [MaxPathHops]: [DefaultExplainHops] when zero,
	// which asks whether the two are related directly.
	Hops int `json:"hops,omitempty"`
}

// Explanation says whether two resources are related and, when they are, by which chain of relationships; when they
// are not, it says why not.
type Explanation struct {
	Page
	// Related is true when a chain of at most the hops that were asked for joins the two.
	Related bool `json:"related"`
	// Reason says why they are not related, and is empty when they are.
	Reason ExplainReason `json:"reason,omitempty"`
	// Nodes and Edges are the chain, as a [Path] holds it. They are empty when the two are not related.
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

// CoverageRequest asks since when, and when not, populations of a connection were observed. A request that names units
// asks about exactly those, and one that names none asks to discover what is observed now.
type CoverageRequest struct {
	// Target names the connection. A connection is required, and a resource is not allowed.
	Target Target `json:"target"`
	// Units are the populations to ask about, at most [MaxCoverageUnits]. Empty asks to discover.
	Units []Unit `json:"units,omitempty"`
	// Type limits discovery to one resource type. It is refused together with units.
	Type string `json:"type,omitempty"`
	// From and To are the window to look for gaps in. The zero To means now.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
}

// Gap is an interval in which a population was not observed, after it was first observed.
type Gap struct {
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
}

// PopulationCoverage is how well one population was observed.
type PopulationCoverage struct {
	Population Population `json:"population"`
	// FirstObserved is the instant the population was first observed: the start of its history. The zero time for one
	// that never was.
	FirstObserved time.Time `json:"firstObserved,omitzero"`
	// ObservedSince is the instant observation of the population began and has gone on since, the zero time when it is
	// not observed now.
	ObservedSince time.Time `json:"observedSince,omitzero"`
	// Gaps are the intervals of the window in which the population was not observed, oldest first.
	Gaps []Gap `json:"gaps,omitempty"`
}

// CoverageResult is the coverage of the populations of a connection.
type CoverageResult struct {
	Page
	Populations []PopulationCoverage `json:"populations"`
}

// CatalogRequest asks what the history of a connection holds.
type CatalogRequest struct {
	// Target is the connection to read, or every connection the plugin can read when it names none.
	Target Target `json:"target"`
}

// CatalogEntry is a name with how many times it occurs.
type CatalogEntry struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// CatalogResult lists what the populations the plugin may read hold now, for completion and filters.
type CatalogResult struct {
	Page
	// Types are the resource types, with the number of resources of each.
	Types []CatalogEntry `json:"types"`
	// Relationships are the stored relationships, with the number of live edges of each.
	Relationships []CatalogEntry `json:"relationships"`
	// LabelKeys are the label keys, with the number of resources that hold each.
	LabelKeys []CatalogEntry `json:"labelKeys"`
}

// ActionRunsRequest asks for the completed attempts of actions that touched resources, in one of two forms. A request
// whose Target names a resource asks for the runs linked to that one incarnation, newest first, by the time they
// finished, a page at a time. A request whose Target names a connection and no resource asks for the runs that
// touched resources of its populations, which are the types it names as Units (every population of the connection
// that the plugin may read when it names none): they come oldest first, in the order the history recorded them.
type ActionRunsRequest struct {
	// Target names the connection, and the resource of the form that is about one. A resource must name its
	// incarnation, which a node, a version or a node change gives: a match of a find and the end of an edge change do
	// not.
	Target Target `json:"target"`
	// Units name the populations of the form that is about populations. A resource names none.
	Units []Unit `json:"units,omitempty"`
	// From and To are the window. For the runs of one resource From is the earliest instant, inclusive, To is the end,
	// exclusive, and the window applies to the time the run finished. For populations From is the start, exclusive, and
	// To the end, inclusive.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// Limit is the page size: [DefaultActionRuns] when zero, at most [MaxActionRuns].
	Limit int `json:"limit,omitempty"`
	// Cursor continues an answer: the Next of the page before it.
	Cursor string `json:"cursor,omitempty"`
}

// ActionOrigin identifies the finding behind a fix or rollback. OfRun names the earlier run only when it is
// independently admitted.
type ActionOrigin struct {
	Kind         string `json:"kind"`
	CheckID      string `json:"checkID,omitempty"`
	CheckVersion string `json:"checkVersion,omitempty"`
	FindingID    string `json:"findingID,omitempty"`
	FixID        string `json:"fixID,omitempty"`
	OfRun        string `json:"ofRun,omitempty"`
}

// ActionRun describes a run in relation to the requested incarnation or the resources it touched in the requested
// populations. A plugin is told the run and what it touched, and nothing of who made it or with which parameters.
type ActionRun struct {
	// RunID names a list row. It is a keyed name that is the same for the same run in every read of the host process;
	// it is not the id of a record of the host's activity list.
	RunID     string        `json:"runID"`
	ActionID  string        `json:"actionID"`
	ActorKind string        `json:"actorKind"`
	Origin    *ActionOrigin `json:"origin,omitempty"`
	Started   time.Time     `json:"started,omitzero"`
	Finished  time.Time     `json:"finished,omitzero"`
	Outcome   string        `json:"outcome"`
	// Role and Disposition say what the run did to the resource of a read of one resource.
	Role        string `json:"role,omitempty"`
	Disposition string `json:"disposition,omitempty"`
	Incomplete  bool   `json:"incomplete,omitempty"`
	// Links are the resources of the populations asked about that the run touched. A run of one resource says its Role
	// and Disposition for that resource and no more.
	Links []RunLink `json:"links,omitempty"`
}

// ActionRunsResult is a page of action runs. Follow Next even after a short or empty page.
type ActionRunsResult struct {
	Runs []ActionRun `json:"runs"`
	Next string      `json:"next,omitempty"`
	// Settled is the instant up to which the answer to a read of populations is complete, and the zero time for the
	// runs of one resource and when the history cannot say.
	Settled time.Time `json:"settled,omitzero"`
	// Truncation reports a cut of the links of a run or a scan that ended early.
	Truncation *Truncation `json:"truncation,omitempty"`
	// Skipped lists the connections the read reached for and did not read, each with why.
	Skipped []Skipped `json:"skipped,omitempty"`
}
