// Package logtest helps the authors of a log plugin, contract v2, test it against the real
// manager of the SDK without a process, a network or a real clock.
//
// It has three parts, which a plugin author may use together or apart:
//
//   - Resolver is a programmable logsv2.SourceResolver: it lists the sources it was given, and
//     then reports Added, Updated and Removed events when the test says so, and closes its event
//     channel on demand.
//   - Kind is a programmable source kind: each source has a Script that says which lines its
//     stream gives, when it blocks, how it ends and how it fails.
//   - Harness builds a logsv2.Manager on a fake clock around a Resolver and a Kind (or around the
//     author's own resources and kinds), opens one session, and records what the session sends:
//     batches with their source tables resolved to source ids, events and summaries. Its wait
//     helpers fail the test with a message that says what was awaited and what the session looked
//     like, and never hang.
//
// Time in a harness is a fake clock that the test moves (Harness.Advance), so nothing that a test
// asserts depends on how fast the machine is. A line waits logsv2.BatchDelay of that clock for
// its batch: a test that wants the line moves the clock (Harness.FlushLines).
package logtest
