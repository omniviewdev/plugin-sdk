# Read the host graph

The host records the resources your plugin lists, the relationships between them, and what changed and when. Your plugin's backend can read that record, and follow it, through the `hostgraph` package. Use it when your code needs to know how its own resources relate or what happened to one of them, and the answer is already in the graph: you do not list the resources again.

```go
graph := plugin.HostGraph() // sdk.Plugin: calls return hostgraph.ErrUnavailable until the host binds the service

around, err := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{
	Target: hostgraph.Target{Connection: connectionID, Reference: &reference},
	Down:   2,
})
```

The package states its surface, `sdk/graph-queries@1`, and the version of the binding, `hostgraph.Version`, which the [wire table](capabilities.md#wire-and-contract-versions) lists. [Package documentation](../pkg/v1/hostgraph/doc.go) is the reference; this page is the way in.

## What you can read

Every call is a read. The host makes it as your plugin, so you read your own connections and nothing of any other plugin.

| Method | Reads |
| --- | --- |
| `Info` | Whether the history can be read, and whether recording is on for a connection. |
| `Neighbourhood` | The resources around one resource, the edges between them, and optionally counts of the first hop. |
| `History` | The versions of one resource, newest first, or how many there are. |
| `Changes` | What changed in a window, around one resource or in the populations of some connections, with the action runs that touched them. |
| `Diff` | The net difference around a resource between two instants. |
| `Find` | Resources by prefix, name, labels or key, or counts of the resources of some types. |
| `Path` | The shortest chain of relationships between two resources. |
| `Explain` | Whether two resources are related, and how or why not. |
| `Coverage` | Since when, and when not, populations were observed. |
| `Catalog` | The types, relationships and label keys the connection holds now. |
| `ActionRuns` | The completed attempts of actions that touched a resource or populations. |
| `Watch` | A stream of the changes of what the request names. |

A plugin does not get what only a person at a window of the host sees: statements, the links that keys make between plugins (stubs, the linked read, the count of dependents), another plugin's resources, the size of the history, or who ran an action and with which parameters. The package documentation lists each. The host may admit more later behind a grant; no signature here changes when it does.

## Read the marks

An empty answer can mean that nothing is there, or that nobody was looking. Every answer that can say so carries a `Coverage`, a `Truncation` and, for a page, a cursor:

- `Coverage.Partial`, `Unobserved` and `Skipped` say which populations and connections the answer does not rest on.
- `Truncation` says whether a bound cut the answer. A truncated answer is the first part of the complete one.
- A `Count` is exact unless `AtLeast` is set, and a type with no count says why (`CountReason`). "Not counted" is not zero.
- Follow `Page.Next` until it is empty. A page may be short, or empty, and still have a cursor.

## Names and handles

An answer names a resource of yours by its connection and its reference, and gives it a `Handle`. A handle is opaque and sealed for your plugin process: it is different in every answer, it opens only for the process it was given to, and it stops opening when the process restarts. Give one back as `Target.Handle` where you would name a resource. Compare resources by `Resource.AddressKey`, never by a handle.

## Watch without polling

```go
stream, err := graph.Watch(ctx, hostgraph.WatchRequest{
	Connections: []hostgraph.WatchConnection{{Connection: connectionID, Types: []string{"widgets"}}},
})
if err != nil {
	return err // a refusal (FORBIDDEN, RESOURCE_LIMIT, ...) is the error of Watch itself
}
defer stream.Close()
for {
	delta, err := stream.Recv() // blocks: nothing is polled
	if err != nil {
		return err // io.EOF: the host ended the watch; the error of ctx: ctx ended
	}
	if delta.Reset != nil {
		// Your picture may be stale: read what you follow again. The delta holds no changes.
		continue
	}
	apply(delta.Nodes, delta.Edges, delta.Runs)
	cursor = delta.Cursor // keep it: WatchRequest.Cursor continues a watch that ended
}
```

A plugin that does not read its stream does not hold the host back: what the host cannot keep arrives as a reset. A plugin holds only a few watches at a time.

## Errors

Errors are the SDK's resource errors: read the code with `resourcev2.ErrorCode(err)`. `FORBIDDEN` (the plugin may not read it), `NOT_FOUND` (never recorded, out of reach, or a handle that does not open: one answer), `INVALID_REQUEST`, `RESOURCE_LIMIT`, `RESET_REQUIRED` (the connection changed between pages: start again), `UNAVAILABLE` (the history is off, being cleared or not recorded), `TIMEOUT`, `CANCELLED` and `INTERNAL`. The host's text of an error it did not classify never reaches your plugin.

A host built before this package never binds the service, and every call returns `hostgraph.ErrUnavailable`. A plugin built before it answers `Unimplemented` to the host's bind and reads no graph.

## Test without a host

`hostgraph/hostgraphtest` serves a small graph from memory over a real gRPC connection, so your test reads and watches exactly as your plugin does:

```go
host := hostgraphtest.New(t, "acme")
host.Put(hostgraphtest.Resource{Ref: hostgraphtest.Ref{Connection: "prod", Type: "widgets", Name: "w1"}})
host.Commit()

graph := host.Client() // a *hostgraph.Client over the connection
stream, _ := graph.Watch(ctx, hostgraph.WatchRequest{Connections: []hostgraph.WatchConnection{{Connection: "prod"}}})

host.Put(hostgraphtest.Resource{Ref: ref, Facts: map[string]any{"size": 9}})
host.Commit()               // feeds the watch
delta, _ := stream.Recv()   // the change, with no sleep
```

The host's clock is the test's: `Commit` stamps the changes and moves it on, and `Advance` moves it by hand. `Reset` feeds the watches a reset and `Retire` ends them as the host does when the process retires. The double does not hold keys, finds by identifier or counts by a fact (they answer `UNSUPPORTED`); everything else of the surface it answers from its own graph.

## For a host implementation

`hostgraphtest.Standard()` is a small graph told as the commits that made it, and `hostgraphtest.Conform` holds a HostGraph server to the golden wire fixtures in `hostgraphtest/fixtures`: one request and one answer for each read, as protojson. A host that loads `Standard()` into its history at the instants `InstantOf(n)` answers the fixtures exactly (handles are never compared). The in-memory host passes the same cases, and `HOSTGRAPH_UPDATE=1 go test ./pkg/v1/hostgraph/hostgraphtest` rewrites them when the contract changes on purpose.
