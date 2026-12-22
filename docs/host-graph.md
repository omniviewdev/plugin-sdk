# Read the host graph

The host records the resources your plugin lists, the relationships between them, and what changed and when. Your plugin's backend can read that record, and follow it, through the `hostgraph` package. Use it when your code needs to know how its own resources relate or what happened to one of them, and the answer is already in the graph: you do not list the resources again.

```go
graph := plugin.HostGraph() // sdk.Plugin: calls return hostgraph.ErrUnavailable until the host binds the service

around, err := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{
	Target: hostgraph.Target{Connection: connectionID, Reference: &reference},
	Down:   2,
})
```

The package states its surface, `sdk/graph-queries@1`, and the version of the binding, `contract.HostGraphWire`, which the [wire table](capabilities.md#wire-and-contract-versions) lists. [Package documentation](../pkg/v1/hostgraph/doc.go) is the reference; this page is the way in.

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

A plugin can read relationships between its own resources, but not the facts recorded on edges. It does not get statements, links that keys make between plugins (stubs, the linked read, the count of dependents), another plugin's resources, the size of the history, or who ran an action and with which parameters.

## Read the marks

An empty answer can mean that nothing is there, or that nobody was looking. Every answer that can say so carries a `Coverage`, a `Truncation` and, for a page, a cursor:

- `Coverage.Partial`, `Unobserved` and `Skipped` say which populations and connections the answer does not rest on.
- `Truncation` says whether a bound cut the answer. A truncated answer is the first part of the complete one.
- First-hop and population counts can be `notCounted` when the host cannot prove access to every member. Check `Counts.Reason` or `CountRow.Reason` before using a count. A missing count is not zero. A returned `Count` is exact unless `AtLeast` is set.
- Follow `Page.Next` until it is empty. A short or empty page can still have a cursor. Keep the request unchanged, including its instants and filters. Only `History` lets you change page size. Resume a watch with the same root or populations.
- Do not rely on an order the contract does not give. The edges of a `Neighbourhood`, and the changes of one kind (resources, relationships or runs) that share an instant, come in no order that a host promises: read an edge by the two nodes it joins (`Edge.Source` and `Edge.Target` are positions in `Nodes`). The instants of the changes are in order, and at one instant the changes of resources come before those of relationships and those before the runs. The nodes and the edges of a `Path` and of an `Explain` are the chain, in order.
- A newer host can send an unfamiliar state, direction, origin, cause or reason. The SDK leaves that word empty unless empty would mislead. An unknown reason becomes `notCounted` for a missing count, `notRecorded` when no relationship was shown, or `unknown` for a version that ended. Read again for a change of unknown kind or a reset of any cause.

The zero Go time means an omitted bound. A supplied instant must be positive in microseconds since the Unix epoch. When you set both ends of a window, `To` must be after `From` at that precision.

## Names and handles

An answer names a resource of yours by its connection and its reference, and gives it a `Handle`. A handle is opaque and sealed for your plugin process: it is different in every answer, it opens only for the process it was given to, and it stops opening when the process restarts. Give one back as `Target.Handle` where you would name a resource. Compare resources by `Resource.AddressKey`, never by a handle.

`Target.PluginID` is empty for your own plugin. You may name your own plugin instead, on one or both ends of a `Path` or an `Explain`, in any mix: the `hostgraph` package does not know your plugin's ID, so it leaves each end as you wrote it, and the host takes an empty plugin and your own for one and refuses any other plugin with `FORBIDDEN`.

A cursor is bound to your plugin process in the same way, and to the request it continues. A plugin that restarts starts again without a cursor: the host answers `INVALID_REQUEST` to a cursor that an earlier process was given, so do not keep one across a restart.

A node, a node change and a version carry the incarnation of the resource, which is your plugin's own name for the object when you gave one, and the link of a run names the resource as the run recorded it. The two ends of an edge change (in `Changes`, in a `Diff` and in a watch) and a `Match` of a find name the resource by its address alone, so do not read an incarnation from them. The handle of a node remembers the incarnation: if the object was replaced, a read pinned to the old incarnation returns `NOT_FOUND` at the new instant. `ActionRuns` by resource instead lists runs for the exact incarnation you name, including an older one, and it needs one. Take the resource from a node, a version or a node change, and not from a match or an edge:

```go
found, _ := graph.Find(ctx, hostgraph.FindRequest{Target: hostgraph.Target{Connection: connectionID}, Type: "widgets", Prefix: "w"})
around, _ := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: found.Matches[0].Resource.Target()})
runs, _ := graph.ActionRuns(ctx, hostgraph.ActionRunsRequest{Target: around.Nodes[0].Resource.Target()}) // a node names the incarnation
```

`RunID` and `ActionOrigin.OfRun` are opaque names, consistent for the same run within a host process. They are not Activity IDs. A rollback names its earlier run only if you can read that run independently.

## Read an earlier instant

A read `At` an earlier instant tells how things stood then, and says how each resource stands now: `Node.State` and `Match.State` are `live` when the object you were told of exists, `historical` when its name belongs to another object now, and `removed` when nothing of that name exists. A neighbour that the first commit has and that was deleted since is `removed` in that answer. A `Diff` and a window of changes give each change the `Depth` at which the nearer of the two instants reaches the resource, so a neighbour that was removed since the earlier instant has the depth it had then.

## Watch without polling

A plugin watch hears only recorded populations. Check `Info` for the connection and `Coverage` for the types and scopes first. The host can accept a watch on an unrecorded population and never send a change. A watch does not start recording or follow a live source.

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

A slow reader does not hold the host back: what the host cannot keep arrives as a reset. One process can hold `hostgraph.MaxWatches` (16) watches at once. The next `Watch` returns `RESOURCE_LIMIT`. A watch cursor belongs to your plugin process like any other: a plugin that restarts watches again without one, and reads again what it follows.

## Errors

Read the SDK resource error code with `resourcev2.ErrorCode(err)`:

- `FORBIDDEN`: the plugin cannot read the requested data, for example another plugin's connection.
- `UNAVAILABLE`: your own connection is not connected, or history is off, closed, being cleared or not recorded. A connection that has no recording answers `UNAVAILABLE` ("not recorded") to every read that names it, except `Info`, which reports it `off`, and `Watch`, which is taken and stays silent. A read that names several connections, or none (`Changes` of populations and `Catalog`), is the exception: it reads the connections that have a recording, and answers `UNAVAILABLE` only when none has. The host reads nothing live to make up for it, so no answer to your plugin has the origin `live`.
- `NOT_FOUND`: the resource was never recorded, is out of reach, has a different incarnation, or the handle does not open.
- `INVALID_REQUEST`: for example, a plugin ID without a connection, an invalid window, a request over `hostgraph.MaxRequestBytes`, or the wrong cursor, which includes a cursor that an earlier process was given.
- `RESOURCE_LIMIT`: the request or the number of active watches reached a bound, or a message was larger than the host admits.
- `RESET_REQUIRED`: the connection changed between pages. Start again.
- `TIMEOUT`, `CANCELLED` or `INTERNAL`: the call ended or the host could not answer. Unclassified error text never reaches the plugin.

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

`Commit` stamps changes and advances the clock. An unchanged commit sends nothing. `Advance` moves the clock by hand. `Reset` sends a reset and `Retire` ends watches with `io.EOF`.

Use `host.SetRecorded("prod", "widgets", false)` to model an unrecorded type, or pass an empty type for the entire connection. The double has no live backend, as the host has none for a plugin. With recording off, every read that names the connection returns `UNAVAILABLE`, `Info` for the connection reports `off`, and an accepted watch stays silent. With no readable populations, `Info` without a connection returns `FORBIDDEN`. `Link` returns `INVALID_REQUEST` for a relationship across connections.

The double names a resource with its incarnation where a host does (a node, a node change, a version) and leaves it out where a host need not (the ends of an edge change and a match), so that a test does not come to rely on one. It says how a node stands now whatever instant you read, and gives each change of a diff the distance from the root at which the nearer instant reaches it.

First-hop and population counts default to `notCounted`. Pass `hostgraphtest.WithCertifiedCounts()` to `New` to model a host that can certify whole populations. Key and identifier searches return `UNSUPPORTED` in the double.

## For a host implementation

Load `hostgraphtest.Standard()` at the commit instants `InstantOf(n)`, then call `hostgraphtest.Conform(t, conn, false, driver)`. The golden protojson fixtures compare each read without pinning handles, opaque run names, the host version or promptness. The comparison preserves references between runs. Pass `true` instead of `false` if the history cannot reproduce the commit instants.

The comparison asks for what the contract gives, and no more. It does not compare the order of the edges of a neighbourhood, or the order of the changes of one kind that share an instant. It compares the instants and their order, and which changes share an instant: with `true`, the instants are the host's own, but changes that the golden answer puts at different instants still come at different instants, in the same order. It does not compare the incarnation on the ends of an edge change or on a match. It compares everything else: the depth of each node and of each change, the state of each node (as it stands now), and the incarnation of nodes, node changes and versions.

The `WatchDriver` operates on the same host. `Conform` uses it to publish changes, reset watches and retire the process. It checks acceptance, refusal, resume, slow readers, cancellation and retirement EOF, so use a fresh host for each run. The double implements `WatchDriver`. Regenerate the fixtures after an intentional contract change with `HOSTGRAPH_UPDATE=1 go test ./pkg/v1/hostgraph/hostgraphtest`.

### Serve the service to a plugin process

`lifecycle.Client.ServeHostGraph(ctx, service, options...)` serves the service to one plugin process and binds it. The options are the host's own `grpc.ServerOption`s for the server that carries the service, so that the host can audit and charge every call, and bound the size of a message, where every call passes:

```go
stop, err := client.ServeHostGraph(ctx, service,
	grpc.ChainUnaryInterceptor(audit.Unary),        // each read
	grpc.ChainStreamInterceptor(audit.Stream),      // each watch
	grpc.MaxRecvMsgSize(hostgraph.MaxRequestBytes), // the largest request that a plugin sends
	grpc.StatsHandler(audit.Stats),                 // every call, including a read that gRPC refuses first
)
```

- An interceptor runs before the SDK decodes a request into its own types and holds it to the bounds of the package, so it sees every call that gRPC hands on. It also sees the status that the call ends with: a call that the SDK refuses as invalid, one over `MaxRequestBytes` included, ends `InvalidArgument` ("INVALID_REQUEST") and never reaches your service, so audit and charge it in the interceptor.
- gRPC refuses a unary request over the receive bound with `ResourceExhausted` before any interceptor runs. A plugin reads it as `RESOURCE_LIMIT`. To count those calls too, add a `grpc.StatsHandler`, which sees every call. A watch is different: the stream handler reads its request, so a stream interceptor sees a watch over the bound, and the status it ends with.
- Bound what you receive by `hostgraph.MaxRequestBytes` (512 KiB). It admits every request that keeps to the other bounds, and the SDK refuses a larger request on both sides with `INVALID_REQUEST`, so a plugin on this SDK never meets your bound by accident. It is derived from the `Max` constants: the largest requests are a coverage and a read of the runs of populations that name `MaxCoverageUnits` populations, which take under 400 KiB, and every other request takes under 70 KiB. A lower bound refuses requests that are valid, and a plugin reads that as `RESOURCE_LIMIT`.
- An interceptor that refuses a call returns a status, which reaches the plugin as an error of the SDK: `ResourceExhausted` is `RESOURCE_LIMIT`, `Unavailable` is `UNAVAILABLE`, `Unimplemented` is `UNSUPPORTED`, `Canceled` is `CANCELLED`, `DeadlineExceeded` is `TIMEOUT`, and a status with any other code is `INTERNAL`, with no sentence.
- The options that the broker gives the server (its credentials), and the SDK's own (a stop does not wait for the handlers of calls that a plugin holds open), follow yours and win a conflict: the credentials, and the way the server stops, are not yours to change. The call keeps its own copy of your options. A host that builds its own gRPC server sets the same options on it, and registers the service with `hostgraph.RegisterServer`.
