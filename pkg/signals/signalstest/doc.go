// Package signalstest is what the author of a signals provider runs the provider against. Run checks the provider for
// every rule of the contract that a test can tell, in the process and through the glue of the SDK, and fails the test
// once for each rule that the provider breaks, naming the rule.
//
//	func TestMyProviderKeepsTheContract(t *testing.T) {
//		p := newProvider(memory)
//		signalstest.Run(t, p, signalstest.Fixtures{ /* what the memory holds */ })
//	}
//
// The provider is wired to a source that holds what the fixtures say, and the kit reads the provider's answers and
// compares them: the kit never looks into the provider. The minimal provider (package minimal) is a provider that
// passes, and the template of the signals part of a plugin.
//
// # What it checks
//
//   - catalog: Describe answers, and its catalog is valid. A text that has a control or a format character is the rule
//     text, and a log body that the log body rule refuses is the rule body, wherever they are found.
//   - pair: every pair of a described signal and a subject that it covers gets a value or a status, once. A signal that
//     the catalog does not describe is never answered with a value (undescribed).
//   - gap: a gap of the source is a status or a null, never a zero (gap). A value is the one that the source holds
//     (value), and the time of its observation is the source's, never the instant of the call (observedAt): the kit
//     reads at two instants.
//   - sort: a series ascends in time, and rows come in the order that the read asked for, newest first and oldest
//     first.
//   - shape: every shape of read that a descriptor claims is made, and returns: a current value, a series on a grid and
//     as raw samples (a window with no step), rows newest first and oldest first. A read that does not return when its
//     context is cancelled is failed.
//   - labels: the labels of a series are the same in two reads of the same source.
//   - budget: an answer is within the budgets of a read: the rows that it asked for, the points and series that a read
//     may hold, the bytes of a frame and of a response.
//   - selection: a logs signal that says it selects rows is read with a selection of no source, and answers no line.
//   - deadline: with the source held (Fixtures.Hold) past the deadline of the call, in a bubble of testing/synctest,
//     the call returns with what it has and the status failed for the rest.
//   - the live session, for a provider that streams: the frames are numbered 1, 2, 3 and carry each table entry once
//     (sequence, tables); the provider sends nothing from Open that does not fit in the first credit (preOpen); a
//     host that gives no credit gets a provider that waits, loses no line and reads no more of its source than the
//     credit and two batches (credit); the session ends once, when its source does, and nothing is sent to it after
//     (end); and a session stops when the host closes it or cancels the stream, and the provider's workers let go of
//     the source (cancel). The source says what was read from it and what is open (LogSource).
//   - the live session of events, for a signal of events that streams (Fixtures.Events): the source holds more events
//     since the start of the request than a session's credit, the host takes nothing at first, one more event comes
//     while the session waits, and when the session says that it is ready the host has every one of them (ready).
//   - settings, for a provider that is a signals.Configurer (Fixtures.Configure), through the glue: the form is valid,
//     names no secret and only declared slots, and no answer holds a secret; a test of values that are not saved uses
//     no credential (credential); the datasource of the fixtures is saved twice and listed once, tested, and removed
//     twice (configure); the discovery and the preview of the fixtures answer within their caps and of the connection
//     and the subject that were asked (discover, preview). With a live session, a save over the datasource and its
//     removal neither end the session nor take a line from it (reconfigure). With a saved datasource that cannot be
//     reached, Describe still answers (catalog). A datasource that uses a slot is pointed at a server of the kit that
//     redirects to another, and no credential reaches the second (credential). This sees a provider that reads over
//     plain HTTP, and not one that presents a client certificate.
//
// # How it runs
//
// Describe and Query run on the provider, and on the client of pkg/signals/plugin that talks to the provider's server
// over an in-memory connection, with each message marshaled and admitted as the wire does it. A live session runs
// through that client and server only: the credit, the numbering and the end of a session are the glue's, and the
// provider is held to what it does with them.
//
// Time is a bubble of testing/synctest, and nothing sleeps: a held call is asked past its deadline on the bubble's
// clock, which advances when every goroutine waits. The one thing that the kit cannot do is stop a goroutine of the
// provider's that never returns: it ends the bubble with a deadlock. Fixtures.Stream.Source's End, which the kit calls
// when it has done with a session, is what lets a provider that waits on its source go on.
//
// One wait is of the clock outside a bubble: a read that does not return is waited for, then asked to stop by its
// context and waited for again, before it is given up. It decides nothing for a provider that returns. A loop that
// never looks at its context cannot be told from a slow one by anything but a wait, and it cannot be stopped; it is
// left running.
//
// A failure is in the words of the kit and of the SDK. It holds no byte that the provider sent, and never the text of
// an error that the provider returned: a provider's text may be hostile or secret, and a failure goes into a log. A
// signal is named by its place in the catalog.
//
// A test that needs a bubble of its own cannot call Check inside one, because bubbles do not nest.
package signalstest
