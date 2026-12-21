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

A plugin can read relationships between its own resources, but not the facts recorded on edges. It does not get statements, links that keys make between plugins (stubs, the linked read, the count of dependents), another plugin's resources, the size of the history, or who ran an action and with which parameters.

## Read the marks

An empty answer can mean that nothing is there, or that nobody was looking. Every answer that can say so carries a `Coverage`, a `Truncation` and, for a page, a cursor:

- `Coverage.Partial`, `Unobserved` and `Skipped` say which populations and connections the answer does not rest on.
- `Truncation` says whether a bound cut the answer. A truncated answer is the first part of the complete one.
- First-hop and population counts can be `notCounted` when the host cannot prove access to every member. Check `Counts.Reason` or `CountRow.Reason` before using a count. A missing count is not zero. A returned `Count` is exact unless `AtLeast` is set.
- Follow `Page.Next` until it is empty. A short or empty page can still have a cursor. Keep the request unchanged, including its instants and filters. Only `History` lets you change page size. Resume a watch with the same root or populations.
- A newer host can send an unfamiliar state, direction, origin, cause or reason. The SDK leaves that word empty unless empty would mislead. An unknown reason becomes `notCounted` for a missing count, `notRecorded` when no relationship was shown, or `unknown` for a version that ended. Read again for a change of unknown kind or a reset of any cause.

The zero Go time means an omitted bound. A supplied instant must be positive in microseconds since the Unix epoch. When you set both ends of a window, `To` must be after `From` at that precision.

## Names and handles

An answer names a resource of yours by its connection and its reference, and gives it a `Handle`. A handle is opaque and sealed for your plugin process: it is different in every answer, it opens only for the process it was given to, and it stops opening when the process restarts. Give one back as `Target.Handle` where you would name a resource. Compare resources by `Resource.AddressKey`, never by a handle.

A handle also remembers the resource's incarnation. If the object was replaced, a read pinned to the old incarnation returns `NOT_FOUND` at the new instant. `ActionRuns` by resource instead lists runs for the exact incarnation you name, including an older one.

`RunID` and `ActionOrigin.OfRun` are opaque names, consistent for the same run within a host process. They are not Activity IDs. A rollback names its earlier run only if you can read that run independently.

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

A slow reader does not hold the host back: what the host cannot keep arrives as a reset. One process can hold `hostgraph.MaxWatches` (16) watches at once. The next `Watch` returns `RESOURCE_LIMIT`.

## Errors

Read the SDK resource error code with `resourcev2.ErrorCode(err)`:

- `FORBIDDEN`: the plugin cannot read the requested data, for example another plugin's connection.
- `UNAVAILABLE`: your own connection is not connected, or history is off, closed, being cleared or not recorded.
- `NOT_FOUND`: the resource was never recorded, is out of reach, has a different incarnation, or the handle does not open.
- `INVALID_REQUEST`: for example, a plugin ID without a connection, an invalid window or the wrong cursor.
- `RESOURCE_LIMIT`: the request or the number of active watches reached a bound.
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

Use `host.SetRecorded("prod", "widgets", false)` to model an unrecorded type, or pass an empty type for the entire connection. The double has no live backend. With recording off, history reads return `UNAVAILABLE`, `Info` for the connection reports `off`, and an accepted watch stays silent. With no readable populations, `Info` without a connection returns `FORBIDDEN`. `Link` returns `INVALID_REQUEST` for a relationship across connections.

First-hop and population counts default to `notCounted`. Pass `hostgraphtest.WithCertifiedCounts()` to `New` to model a host that can certify whole populations. Key and identifier searches return `UNSUPPORTED` in the double.

## For a host implementation

Load `hostgraphtest.Standard()` at the commit instants `InstantOf(n)`, then call `hostgraphtest.Conform(t, conn, false, driver)`. The golden protojson fixtures compare each read without pinning handles, opaque run names, the host version or promptness. The comparison preserves references between runs. Pass `true` instead of `false` if the history cannot reproduce the commit instants.

The `WatchDriver` operates on the same host. `Conform` uses it to publish changes, reset watches and retire the process. It checks acceptance, refusal, resume, slow readers, cancellation and retirement EOF, so use a fresh host for each run. The double implements `WatchDriver`. Regenerate the fixtures after an intentional contract change with `HOSTGRAPH_UPDATE=1 go test ./pkg/v1/hostgraph/hostgraphtest`.
