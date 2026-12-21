// Package hostgraph reads the graph that the host keeps of a plugin's own connections, from the backend of that plugin.
//
// The host records the resources a plugin lists, the relationships between them and what changed and when. A plugin's
// backend reads that record through [Service], and follows it with [Service.Watch]. Every call is made as the plugin
// the host started the process for: a plugin never says who it is, and the host decides what it may read. Today that is
// the connections of the plugin itself, and nothing of any other plugin.
//
//	graph := plugin.HostGraph() // from the sdk package: calls fail until the host binds the service
//	around, err := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{
//		Target: hostgraph.Target{Connection: "prod", Reference: &reference},
//		Down:   2,
//	})
//
// A plugin test reads and watches over a real gRPC connection, without a host, through the double in
// [github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest].
//
// # Surface sdk/graph-queries@1
//
// The package states one surface. These are its items, and a change to any of them is a change to the surface:
//
//   - The reads, one method of [Service] for each: Info, Neighbourhood, History, Changes, Find, Path, Diff, Explain,
//     Coverage, Catalog and ActionRuns, and the request and the answer of each.
//   - The follow: [Service.Watch], its [WatchRequest], its [Stream] of [Delta] values and the [Reset] that tells a
//     reader to read again.
//   - The names: [Target] (a connection, and a resource by reference or by [Handle]), [Resource] (what an answer
//     names), [Handle] and the words of [Cause], [SkipReason], [UnreadReason], [NodeState], [Sense], [Origin],
//     [EndReason], [ChangeKind], [CountDirection], [CountReason], [PathDirection], [ExplainReason], [ResetCause] and
//     [UnavailableReason].
//   - The marks that say how far to trust an answer: [Coverage], [Truncation], [Page] and [Count].
//   - The errors: the codes of the SDK's resource errors (see Errors).
//   - The bounds: every Max constant and every Default constant.
//   - The binding: [Version], [Binding], [RegisterServer], [NewClient] and the [Client] they make.
//
// The surface leaves out what the host does not admit for the backend of a plugin. A window of the host reads more
// than a plugin does, and this package does not offer what only a window may ask:
//
//   - Statements. A plugin runs none, whatever its grant (the host refuses them with FORBIDDEN).
//   - Reads of the links that keys make between plugins: the link modes, stubs, Via, the linked read and the count of
//     dependents. A plugin reads the edges that resources declare in its own connections, without edge facts.
//   - Resources of other plugins, and any root outside the plugin's own connections.
//   - What only a person at a window sees: the size and the usage of the history, the settings it runs with, the
//     session and the parameters of an action run, and the state and nudge parts of a watch.
//
// The host may admit more of these to a plugin later, behind a grant. A later grant adds members and no signature
// changes here: the one place a plugin names another plugin, [Target.PluginID], is already in the contract.
//
// # Names, handles and references
//
// A [Resource] of the plugin's own plugin carries its connection and its reference, which is how the plugin names
// the resource to its own backend and to the host, and an opaque [Handle]. A handle is the resource sealed for this
// plugin process: it holds no address in clear, it is made afresh for every answer so that two handles of one
// resource are never equal, and it opens only for the process it was given to. A plugin gives a handle back as
// [Target.Handle] wherever it names a resource. Never compare, parse or store handles: they stop opening when the
// plugin process restarts.
//
// A cursor is bound to the plugin process as a handle is, and to the request it continues. A plugin that restarts
// starts again without a cursor: the host answers INVALID_REQUEST to a cursor that an earlier process was given, so
// never keep a cursor across a restart.
//
// The reference of a resource holds the incarnation of the object, the plugin's own identifier for it, when the
// plugin gave one. A [Node], a [NodeChange] and a [ResourceVersion] carry it. The link of a run names the resource as
// the run recorded it, so it carries one only when the run held one. The two ends of an [EdgeChange] (in changes, in
// a watch and in a diff) and a [Match] of a find name the resource by its address alone, and no host is asked to say
// more: do not read an incarnation from them. [Service.ActionRuns] about one resource needs the incarnation, so take
// the resource from a node, a version or a node change, and not from a match or an edge.
//
// A run ID (including [ActionOrigin.OfRun]) is an opaque name, consistent for the same run within a host process.
// It is not the ID of an Activity record. An earlier run is named only when the plugin can read it independently.
//
// # Marks
//
// An empty answer can mean that nothing is there or that nobody was looking. Read the marks before you conclude:
//
//   - [Coverage] says which populations were not observed, which connections were skipped and why, and whether the
//     read reached before the start of the history.
//   - [Truncation] says whether a bound cut the answer and which. A truncated answer is the first part of the complete
//     one, never a different one.
//   - [Count] is exact unless AtLeast is set. A count never says "about".
//   - First-hop and population counts may be [CountNotCounted] when the host cannot certify access to every member.
//     Check [Counts.Reason] or [CountRow.Reason] before using the count. "notCounted" is not zero.
//
// # Order
//
// The contract orders what it says it orders, and no more. The edges of a [Neighbourhood] have no order: an edge names
// its two nodes by their positions in Nodes, so read an edge by the nodes it joins. The changes of one kind
// (resources, relationships or runs) that share an instant have none either, and two hosts may list them differently.
// The instants are in order, and at one instant the changes of resources come before the changes of relationships and
// those before the runs. A [Path] and an [Explanation] are told in the order of the chain.
//
// A host may add new words to its answers. The SDK leaves unknown words empty except where empty would mislead:
// a missing count gets [CountNotCounted], an unproven relationship [ExplainNotRecorded] and an ended version
// [EndUnknown]. Do not infer state, direction or origin from an empty word. A change of unknown kind still calls
// for a fresh read, and a [Reset] always means read again.
//
// # Paging and instants
//
// A read that pages returns [Page.Next]: give it back as Cursor on the same request until it is empty, even after
// a short or empty page. Keep the original target, instants, filters and page size. Only [HistoryRequest] may
// change page size between pages. Resume a watch with the same root or populations. All cursors are opaque, and each
// is bound to the plugin process that was given it.
//
// An instant is a [time.Time]: the zero value means "not set", and is the default of the field (now, or no
// bound). A set instant must be positive in microseconds since the Unix epoch. When both bounds are set, To
// must be after From at that precision.
//
// # Watching
//
// [Service.Watch] opens a stream of changes. Read it with [Stream.Recv]; nothing is polled and no timer runs. A
// [Delta] with a [Reset] holds no change: it says the reader's picture may be stale, and to read what it follows
// again. A reader that is slow is not waited for: the host drops what it cannot hold and says Reset. The stream ends
// when its context ends, when [Stream.Close] is called, when the host retires the plugin process, and with an error
// when the host refuses or loses the watch. A plugin may hold [MaxWatches] watches at a time (the host answers
// RESOURCE_LIMIT to one more).
//
// A plugin watch hears only recorded populations. An accepted watch on an unrecorded connection or type can stay
// silent indefinitely. Check [Service.Info] for the connection and [Service.Coverage] for the populations first. A
// watch cursor is bound to the plugin process like any other cursor: a plugin that restarts watches again without
// one, and reads again what it follows.
//
// # Errors
//
// Errors are the SDK's resource errors: use [resourcev2.ErrorCode] on an error to read its code, and errors.As with
// *resourcev2.ResourceOperationError for the sentence. The codes a read can return:
//
//   - FORBIDDEN: the plugin may not read what the request names, such as another plugin's connection.
//   - NOT_FOUND: the resource was never recorded, is out of reach, has a different incarnation, or the handle does
//     not open. These are one answer.
//   - INVALID_REQUEST: the request is not valid (for example a plugin ID without a connection, or a request over
//     [MaxRequestBytes]), or a cursor is not the one the host gave this plugin process for this request.
//   - RESOURCE_LIMIT: a bound of the read, or of the plugin's calls and watches, or of the size of a message, was
//     reached.
//   - RESET_REQUIRED: the connection changed while pages were read: start the read again.
//   - UNAVAILABLE: the plugin's connection is not connected, or the history is off, closed, being cleared or not
//     recorded for the connection. A connection that has no recording answers UNAVAILABLE, "not recorded", to every
//     read that names it, except Info, which reports it off, and Watch, which is taken and stays silent. A read that
//     names several connections, or none (a read of the changes of populations, and the catalog), is the exception:
//     it reads the connections that have a recording, and answers UNAVAILABLE only when none has. The host reads
//     nothing live to make up for it: no answer to a plugin has the origin [OriginLive].
//   - TIMEOUT and CANCELLED: the call ended.
//   - INTERNAL: the host could not answer, or answered with something the SDK does not accept.
//
// A plugin built before this package answers Unimplemented to the host's bind and reads no graph; a host built before
// it never binds, and every call returns [ErrUnavailable] (FORBIDDEN is for a refusal by the host).
package hostgraph

// Version is the version of the host graph binding and of the surface it carries. A host and a plugin that disagree
// do not bind. It is the constant of the row "Host graph reads" in the wire table of docs/capabilities.md.
const Version uint32 = 1

// The SDK checks these bounds on both sides of the transport. For opaque cursors and handles they are transport
// limits only: the host checks the exact size and format of the tokens it issues.
const (
	// MaxNeighbourhoodDepth is the deepest a walk goes, in each direction.
	MaxNeighbourhoodDepth = 5
	// MaxNeighbourhoodNodes is the most nodes a neighbourhood holds, the resource it starts from included.
	MaxNeighbourhoodNodes = 250
	// MaxRelationshipFilters is the most relationships a read is limited to.
	MaxRelationshipFilters = 64
	// MaxAttributeNames is the most recorded facts a read may name.
	MaxAttributeNames = 16
	// DefaultHistoryVersions is the page size of a history that names none.
	DefaultHistoryVersions = 50
	// MaxHistoryVersions is the most versions one page of a history holds.
	MaxHistoryVersions = 1000
	// DefaultChangeEntries is the page size of changes that names none.
	DefaultChangeEntries = 200
	// MaxChangeEntries is the most entries one page of changes holds, nodes and edges together.
	MaxChangeEntries = 1000
	// DefaultFindResults is the page size of a find that names none.
	DefaultFindResults = 50
	// MaxFindResults is the most resources one page of a find holds.
	MaxFindResults = 250
	// MaxFindLabels is the most labels a find may name.
	MaxFindLabels = 16
	// MaxCountTypes is the most resource types a find may count.
	MaxCountTypes = 64
	// MaxPathHops is the most relationships a path or an explanation crosses.
	MaxPathHops = 6
	// DefaultExplainHops is how many relationships an explanation crosses when it names no number.
	DefaultExplainHops = 1
	// DefaultActionRuns is the page size of action runs that names none.
	DefaultActionRuns = 50
	// MaxActionRuns is the most action runs one page holds.
	MaxActionRuns = 200
	// MaxCoverageUnits is the most populations one coverage read names.
	MaxCoverageUnits = 256
	// MaxUnobserved is the most populations a coverage lists as not observed.
	MaxUnobserved = 100
	// MaxCatalogEntries is the most entries each list of a catalog holds.
	MaxCatalogEntries = 1000
	// MaxWatches is the most watches one plugin process may hold at once.
	MaxWatches = 16
	// MaxWatchTargets is the most connections and types of a connection one watch names.
	MaxWatchTargets = 32
	// MaxText is the longest text a request names: a plugin, a connection, a type, a relationship, a name, a prefix,
	// a fact or a label key, in bytes.
	MaxText = 512
	// MaxCursorBytes is the transport limit for a History, Find or ActionRuns cursor.
	MaxCursorBytes = 8 << 10
	// MaxWatchCursorBytes is the transport limit for a Changes or Watch cursor.
	MaxWatchCursorBytes = 16 << 10
	// MaxHandleBytes is the transport limit for a resource handle.
	MaxHandleBytes = 16 << 10
	// MaxLabelValueBytes is the longest label value. A value contains no ASCII control characters.
	MaxLabelValueBytes = MaxText
	// MaxIdentifierBytes is the longest identifier a find names.
	MaxIdentifierBytes = MaxText
	// MaxKeyValueBytes is the longest value a find names for a key, such as an ARN.
	MaxKeyValueBytes = 2048
	// MaxRequestBytes is the most bytes the encoding of one request occupies. A client refuses a larger request
	// before it sends it, and a server refuses one that arrives, with INVALID_REQUEST. A host can bound what it
	// receives by it (see grpc.MaxRecvMsgSize), and no request of a plugin that keeps to the bounds above is refused.
	//
	// It is derived from those bounds. The largest requests name populations: a coverage, and a read of the runs of
	// populations, name at most [MaxCoverageUnits] of them, each a type of [MaxText] bytes and a scope of at most
	// [MaxText] bytes of text. A scope takes at most twice its text to encode (its worst entry, a dimension and a value
	// of one letter each, is four bytes of text and eight of encoding), so a population takes under four times
	// [MaxText], and every other request is smaller. The bound also holds the parts that the bounds above leave open:
	// the reference of a resource, and the scope of a watch.
	MaxRequestBytes = MaxCoverageUnits * 4 * MaxText
)

// ErrorDomain is the domain of the error details that carry the code of a failed call across the binding.
const ErrorDomain = "omniview.hostgraph.v1"

// MaxErrorMessageBytes bounds the sentence a classified error carries across the binding. Longer text, and text that
// is not valid UTF-8, is not carried: the receiver gets the code and no sentence.
const MaxErrorMessageBytes = 2048
