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
//     names), [Handle] and the closed words of [Cause], [SkipReason], [UnreadReason], [NodeState], [Sense], [Origin],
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
//     dependents. A plugin reads the edges that resources declare, in its own connections.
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
// # Marks
//
// An empty answer can mean that nothing is there or that nobody was looking. Read the marks before you conclude:
//
//   - [Coverage] says which populations were not observed, which connections were skipped and why, and whether the
//     read reached before the start of the history.
//   - [Truncation] says whether a bound cut the answer and which. A truncated answer is the first part of the complete
//     one, never a different one.
//   - [Count] is exact unless AtLeast is set. A count never says "about".
//   - A type that has no count says why in [CountReason], and "notCounted" is not a zero.
//
// # Paging and instants
//
// A read that pages returns [Page.Next]: give it back as Cursor to read the next page. A page may be short or empty
// and still have a cursor: follow the cursor until it is empty. An instant is a [time.Time]: the zero value means "not
// set", and is the default of the field (now, or no bound). The history keeps microseconds.
//
// # Watching
//
// [Service.Watch] opens a stream of changes. Read it with [Stream.Recv]; nothing is polled and no timer runs. A
// [Delta] with a [Reset] holds no change: it says the reader's picture may be stale, and to read what it follows
// again. A reader that is slow is not waited for: the host drops what it cannot hold and says Reset. The stream ends
// when its context ends, when [Stream.Close] is called, when the host retires the plugin process, and with an error
// when the host refuses or loses the watch. A plugin may hold a few watches at a time (the host answers
// RESOURCE_LIMIT to one more).
//
// # Errors
//
// Errors are the SDK's resource errors: use [resourcev2.ErrorCode] on an error to read its code, and errors.As with
// *resourcev2.ResourceOperationError for the sentence. The codes a read can return:
//
//   - FORBIDDEN: the plugin may not read what the request names: another plugin, or a connection it does not have.
//   - NOT_FOUND: the resource was never recorded, is out of reach, or the handle does not open. These are one answer.
//   - INVALID_REQUEST: the request is not valid, or a cursor is not the one the host gave for this request.
//   - RESOURCE_LIMIT: a bound of the read, or of the plugin's calls and watches, was reached.
//   - RESET_REQUIRED: the connection changed while pages were read: start the read again.
//   - UNAVAILABLE: the history is off, closed, being cleared or not recorded for the connection.
//   - TIMEOUT and CANCELLED: the call ended.
//   - INTERNAL: the host could not answer, or answered with something the SDK does not accept.
//
// A plugin built before this package answers Unimplemented to the host's bind and reads no graph; a host built before
// it never binds, and every call returns [ErrUnavailable] (FORBIDDEN is for a refusal by the host).
package hostgraph

// Version is the version of the host graph binding and of the surface it carries. A host and a plugin that disagree
// do not bind. It is the constant of the row "Host graph reads" in the wire table of docs/capabilities.md.
const Version uint32 = 1

// The bounds of a request. The host holds a request to them and the SDK checks them before it sends one, so that a
// request that cannot be answered fails at once and with the same words.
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
	// MaxWatchTargets is the most connections one watch names.
	MaxWatchTargets = 32
	// MaxText is the longest text a request names: a plugin, a connection, a type, a relationship, a name, a prefix,
	// a fact or a label key, in bytes.
	MaxText = 512
	// MaxCursorBytes is the longest cursor a caller gives back.
	MaxCursorBytes = 8192
	// MaxHandleBytes is the longest handle a caller gives back.
	MaxHandleBytes = 16384
	// MaxLabelValueBytes is the longest value of a label a find names.
	MaxLabelValueBytes = 4096
	// MaxIdentifierBytes is the longest identifier a find names.
	MaxIdentifierBytes = 1024
)

// ErrorDomain is the domain of the error details that carry the code of a failed call across the binding.
const ErrorDomain = "omniview.hostgraph.v1"

// MaxErrorMessageBytes bounds the sentence a classified error carries across the binding. Longer text, and text that
// is not valid UTF-8, is not carried: the receiver gets the code and no sentence.
const MaxErrorMessageBytes = 2048
