// Package promql decodes the answers of the Prometheus HTTP API, a vector and a matrix, into signal frames. It is the
// one decoder that a provider of Prometheus data uses, so that a gap, an absent series and a label mean one thing
// wherever the data came from.
//
// # What goes in and what comes out
//
// Decode takes the body of an answer and a Request. It never builds a query, never sees a URL and never reads a recipe:
// the provider asks Prometheus, and hands over what came back with the signal, the subjects that it asked about, and
// a function that maps the labels of a series to one of those subjects. A current read is answered by a vector and a
// range by a matrix, and an answer of the other kind is refused.
//
//   - A vector becomes one numeric frame, with a row for each subject asked, in the order asked. A row has a value,
//     or it has a status that says why not: missing when no series maps to the subject, when the sample is a gap, or
//     when it is older than the read allows, and ambiguous when more than one series maps to it, because a numeric
//     frame holds one value for a subject and nothing here picks one or adds them.
//   - A matrix becomes one series frame for each series. A read with a step is on its grid, and a slot that has no
//     sample is a null. A read with no step keeps the source's own times. A subject that no series maps to is said by
//     one frame of the status missing.
//
// # Gaps, labels and caps
//
// NaN, +Inf and -Inf are a gap: a null, never a value and never zero. The API writes its stale marker as NaN, so a
// stale series is a gap too. A value too large for a float is a gap as well.
//
// The labels of a series are the labels of its value field, sorted by key. Two series of one subject are two frames,
// and nothing is summed. A subject keeps at most signals.MaxSeriesPerSubject series, the first by sorted labels,
// and the frames that are kept say that one was left out with the cause signals.CauseBudget. The frames of one
// answer are held to what the host admits of a response, signals.MaxPoints rows and signals.MaxResponseBytes, and a
// series that would take them past it is left out, with the cause signals.CauseRows or signals.CauseBytes. The
// first 64 series of each subject by sorted labels are chosen first, and the rows are given out to the chosen ones in
// the order of the subjects and labels, so that the frames are the same whatever the order that the series come in.
// The cause budget says that more than 64 series matched the subject, and it does not depend on which were kept.
//
// The identity of a series is never trimmed. A series that has more than signals.MaxLabels labels, or a key or a value
// over its cap in signals.MaxLabelKeyBytes and signals.MaxLabelValueBytes, or a key that two of its labels share, is
// not matched and not kept, and every frame of the answer says so with the cause signals.CauseBytes: a provider whose
// series have more labels than a frame holds aggregates them away in its query. Text that is not UTF-8 is repaired
// before Match sees it, with the cause signals.CauseUTF8. A key that a window refuses is left out of the frame's
// labels, and Match still sees it.
//
// A time of a sample that has a digit past the microsecond that is not zero is refused, because the sample cannot be
// put in the slot that its time names. A member of the answer that is repeated is refused.
//
// # The body
//
// The body is untrusted. Decode refuses a body of more than signals.MaxResponseBytes before it reads it, and the
// provider must read no more than that from the source, because a decoder cannot bound what the provider has already
// read. The decoder reads the body once, except that the data of an answer that comes before its status, or a result
// that comes before its type, is passed over and read again, once, when it is known to be wanted, and that the
// samples of the series that become frames of a matrix are read again from the body, one series at a time. It holds
// what is above, and the labels and the samples of one series.
//
// # Refusals
//
// A refusal is an *Error. Its Kind says what it means to the provider, so that the provider picks the code that the
// host reads and no one parses a sentence. InvalidQuery is the source saying that the query is bad. Unavailable is an
// error of the source of any other kind, and a body that is not an answer of the API. InvalidResult is an answer that
// is not a signal's: a scalar, a string, a native histogram, a type that the read does not ask for, and a sample that
// is not on the grid or in the range of the read. InvalidRequest is a Request that Decode cannot work from. The
// sentence is this package's, and holds no byte of the body, whose text is the source's and untrusted. A refusal comes
// with no frame.
//
// # Cost
//
// The body is read once by a scanner that does not build a value, and a point costs no allocation beyond the growth of
// a column. Every frame is made with the builders of package signals, so it passes Frame.Validate.
package promql
