// Package logs is the logs v2 reader, ported to logs frames: it reads the byte stream of a log source, cuts it into
// lines, and makes the rows of the logs frames that a provider streams. It is written fresh beside logs v2
// (pkg/v2/logs)
// and imports nothing of it, nor of the finite metric types, which are deleted when the old app is removed.
//
// This part is the line read, the severity, the body rule and the batching. A provider's source is an io.ReadCloser, as
// in logs v2: it returns the bytes that its source wrote, and the SDK does the rest.
//
// # Reading
//
// ReadSource reads one source's stream to its end. The stream is cut into lines through a 64 KiB buffer without a copy
// while it is scanned. A line is cut while it is read: what the reader holds of a line is at most MaxLineBytes (1 MiB),
// one buffer and the 32 bytes that a cut looks ahead to see whether it falls inside a colour sequence (it does not, and
// the sequence goes whole into the next piece). A longer line comes as pieces of at most MaxLineBytes, cut between
// characters, and a line is never
// read whole and cut afterwards, so a source that never ends a line costs a piece of memory and not the stream. Only
// the head of a line holds its timestamp, an RFC 3339 time that starts the line and is read to microseconds, and a
// continuation piece has time zero. The last line of a stream that ends without a line break is delivered at io.EOF
// and at an EndedError.
//
// The severity of a line is read once, by severity.Detect, from the line without its timestamp, and only for the head
// of a line: a continuation piece has none, which is a null in the frame, and the lines that the SDK writes itself
// (Lifecycle) have the level that they state and are never read.
//
// Lines are copied into the one slab of a chunk, at most a hundred lines or 256 KiB, and a chunk is handed to the
// receiver before the reader waits for the stream, so that a quiet stream is not held back. The receiver takes the flow
// credit of the chunk first (LineCredit, the bytes of the line and 64 for the line), and a receiver that waits for it
// stops the reader and nothing else: no line is dropped.
//
// # The body rule
//
// A log body is untrusted text. It is held to the rule that text.go states, where the reader copies it: it is UTF-8 (a
// byte that is not part of a character becomes U+FFFD), a tab is kept, an escape sequence of colour is kept as data for
// the window's log view to draw, and every other control character, every other escape, every format character and the
// line and paragraph separators become U+FFFD. A body that the rule changed is flagged and its frame says CauseUTF8. A
// body that it did not change is the bytes of the source.
//
// # Batching
//
// A Batcher groups lines into batches of at most a hundred lines and 1 MiB of body, and a batch is made into the stream
// frame of the session (Batch.Frame) with the numbers that the sink gives. A source and a subject are introduced in the
// frame of the first line that names them, once, and Numbering keeps the numbers. A frame is a stream frame that
// Frame.Validate accepts with the session's tables, and the message that carries it is inside the budgets of the wire:
// 64 MiB for its messages, 8 MiB for its texts and numbers, 5 MiB on the wire, which budget_test.go holds the largest
// batch to with AdmitWire.
//
// # Time
//
// Nothing here holds a timer or a goroutine of its own. ReadSource runs in the goroutine of its caller, and the one it
// waits on at its end is the close of the stream, which it starts and has finished before it returns. A Batcher arms
// nothing: the batch that is open has a Deadline, from the times that its caller gave, and the caller arms the one-shot
// deadline and takes the batch when it passes.
package logs
