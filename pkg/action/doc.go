// Package action defines the shared descriptor and event contract for plugin actions.
//
// # Following
//
// A read action can say what its answer depends on, so that a host keeps a page's view of it current without
// a timer. The declaration is [Descriptor.Follows] with [Descriptor.MinIntervalMs]. A host that binds a page to the
// action (the host's read binding) does this with each field:
//
//   - No Follows: it runs the action once, when the first reader attaches, and keeps the answer. It runs the action
//     again only when a reader asks for a refresh. It never runs it on a timer.
//   - [Follows.Self]: it runs the action again when the record of the action's target has a new revision. The action
//     must be an instance action, which has a target record.
//   - [Follows.Types] with [Follows.Where]: it runs the action again when a record of one of the types changes in the
//     records Where names. [FollowEverywhere] is every scope of the connection. [FollowTarget] is the scope of the
//     target: the scope of the instance, or the query scope of the type target. [FollowNamed] is the scope whose
//     [Follows.Dimension] has the id of the target as its value: an action on the namespace "kube-system" that
//     declares the dimension "namespace" follows the records of its types inside that namespace.
//   - [Descriptor.MinIntervalMs]: it starts a run that a change made owed at most once per interval. One run is in
//     flight and one is owed. Changes that arrive while a run is in flight, or inside the interval, make one run
//     that starts when both are over. Zero means [MinIntervalDefaultMs], one second. A declared value is at least
//     [MinIntervalFloorMs], the finest rhythm in which a host learns of changes, and at most [MinIntervalCeilingMs].
//     It needs Follows: an interval is not a polling period. [Descriptor.MinInterval] gives the interval a
//     descriptor has.
//
// A host runs a followed action without asking anyone, so only a finite read action without a [Confirmation] can
// declare Follows. A write, a stream and an action that asks a question are refused, whatever they follow.
//
// Types are types of the plugin's own catalog, at most [MaxFollowTypes] of them. A descriptor cannot be checked
// against a catalog, which can depend on the connection, so [Validate] checks only the shape of a type. A type that
// the catalog of the connection does not have is never changed, and the answer that follows only it never moves: a
// host checks each type against the catalog it holds, and a plugin's own tests can too.
//
// Follows is part of the descriptor, so it is part of the pin of the descriptor ([DescriptorDigest]). A descriptor
// that declares neither Follows nor MinIntervalMs keeps the bytes and the digest it had before the members existed.
// The codec is strict, so a host built on an SDK before the members refuses a descriptor that carries them: move
// the host and the plugins that declare them to the same SDK.
package action
