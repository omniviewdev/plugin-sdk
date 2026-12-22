// Package logs is the logs v2 reader, ported to logs frames: it reads the byte stream of a log source, cuts it into
// lines, and makes the rows of the logs frames that a provider streams. It is written fresh beside logs v2
// (pkg/v2/logs)
// and imports nothing of it, nor of the finite metric types, which are deleted when the old app is removed.
//
// This part is the line read, the severity, the body rule and the batching, and the scheduler that runs the sources of
// a session: its slots, its flow budget, its resume and its breaker. A provider's source is an io.ReadCloser, as in
// logs v2: it returns the bytes that its source wrote, and the SDK does the rest.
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
// A log body is untrusted text. It is held to the rule of pkg/signals (logbody.go), where the body is made, and again
// where the host admits a frame, which refuses a body that breaks it (signals.RuleLogBody): the cleaner here and the
// check there are one function, so that a body that this package makes is one that Validate accepts, and a plugin that
// does not use this package cannot put an escape sequence in a frame. The rule: it is UTF-8 (a
// byte that is not part of a character becomes U+FFFD), a tab is kept, and a colour sequence is kept as data for the
// window's log view to draw, if every parameter of it is of the list: 0 (reset), 1, 2, 3, 4, 22, 23, 24, the colours
// 30-37, 39, 90-97 (foreground) and 40-47, 49, 100-107 (background), and the extended colours 38;5;n, 48;5;n,
// 38;2;r;g;b and 48;2;r;g;b with each of n, r, g, b at most 255, at most 16 parameters, at most 32 bytes, with
// semicolons and no colon. Every other sequence (blink, reverse, conceal, strike, fonts, titles, links, cursor moves,
// clipboard writes), every other control character, every format character and the line and paragraph separators
// become U+FFFD, and what is left of a refused sequence is inert text. A body that the rule changed is flagged and its
// frame says CauseUTF8. A body that it did not change is the bytes of the source.
//
// The rule has one choke point, the making of a Line: a line is made by a reader (from a source's stream), by NewLine
// and by Lifecycle, and a Line has no field that a caller sets its body through, so no text reaches a frame without the
// rule and the cap of a body (MaxLineBytes, with a cut between characters and between sequences, which the frame says
// with CauseBytes). What the reader holds of a line that the rule makes longer is a chunk: it repairs a segment at a
// time.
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
// # Scheduling
//
// A Scheduler runs the sources of one session and sends what they read to a signals.Sink, which is the whole of what it
// knows of the transport: Next gives the numbers of a frame, Send waits for the host's credit and sends it, Report
// tells of the state of a source. Add gives it a Source (an id, a rank, how to open its stream), Want says which
// sources the session wants, SetLimit sets how many stream at once, Finish says that no source is to be added, and Run
// runs the session until it ends or its context does.
//
// The state machine is the engine (engine.go), which holds no goroutine and no timer, takes the time from its caller
// and says what to do (start a reader, stop one, write a lifecycle line, report a state). The slot rules are its:
// at most Limit sources stream, a source that the host pins goes first, then the lower rank, then the id, a pinned
// source takes the slot of an unpinned one, and a source that waits is told why. At most MaxSources sources are held,
// and a source of a later session never shares anything with this one.
//
// A source that fails opens again after a backoff of 1 s that doubles to 30 s, spread by a fifth, and starts over after
// a stream that stayed open for StableAfter. A session that does not follow fails a source after
// MaxAttemptsWithoutFollow attempts. A failure of a kind that cannot pass (unsupported, not found, invalid) fails the
// source at once; BreakerThreshold of them in a row open the breaker, which frees the slot of the source that failed
// and lets one probe through after a backoff. A source opens at the pace of StartBurst, then one per StartInterval.
//
// Nothing that a stalled sink leaves waiting grows without bound. The frames that wait are bounded by the flow budget
// below. The lifecycle lines, the reports of the state of a source and of its having caught up wait for room in the
// output (maxQueuedOutput items and maxQueuedOutputBytes bytes): lifecycle lines are held, at most maxMarksPerSource
// for a source and maxPendingMarks in all, and one that does not fit is not kept and the next says that some were not;
// a state is the latest of the source, once, whatever it was on the way. The sender wakes the scheduler when the output
// has drained, and what was held back goes then. The report that a source caught up comes after the last line of its
// replay and before the lines that follow it, so when the output has no room for it the lines that follow wait behind
// it, under the flow credit that they took. A removal waits in an ordered queue, at most MaxSources long, and is
// written, with the lifecycle lines of the source, and then its retirement, when the output has room, never
// blocking the loop. A retirement comes after the lines of the source that it retires, and counts against MaxSources
// until the sink has taken it, and the bytes of the entries of a source are reserved at Add and given back by that
// retirement, so that Add refuses a source (ErrTooManySources, ErrTablesFull) before the tables of the session could
// be passed. A subject is retired with the last source that named it, and a number is never reused.
//
// What a session holds is bounded: the lines that wait for the host are held against a budget of
// signals.FlowBudgetBytes for the session and SourceBufferBytes for each source, a reader that cannot take the credit
// of its next chunk waits and no line is dropped, and credit goes back to the source whose lines the host took. A noisy
// source can hold its own share and no more, so a quiet one is not starved. Everything that the host gives back to
// resume with is untrusted: ValidateResume bounds the number of points before anything is allocated, and refuses a
// point without echoing it.
//
// # Sources, selection and the Streamer
//
// A provider gives the package the tables that logs v2 takes, retyped onto the frame (ProviderOptions: Resources with
// a Resolver and the Dimensions of each, Kinds with the Open of each), and gets a Service. Service is a
// signals.Streamer: Open lists the sources of the origin of the request with the resolver of its resource, puts them
// in a catalog, and streams the ones that the selection covers through a Scheduler into the session's sink. Its
// signals.Session answers Update, ListSources and ListFacetValues, and Close ends everything that the session runs.
// Service.Query is the read of rows: the newest lines across the sources of the subjects, up to the limit, in one logs
// frame, with a cursor for the next older page.
//
// What the host sends is untrusted and is checked before it is used. A selection is checked against its caps and only
// ever decides about the sources that the resolver listed: an id that it names which the catalog does not hold selects
// nothing, so a host cannot make the plugin read what the catalog did not offer. A cursor is read as bounded text, and
// a refusal is the SDK's sentence, which holds none of what was sent. What a resolver lists is checked too: a source
// beyond the bounds of its description (the length of its texts, the number of its labels, a control or format
// character in a text that is shown) is dropped alone, the catalog holds at most MaxCatalogSources sources and the
// latest MaxRemovedSources that left it, beside those that a selection pins. The resolver is called in a goroutine of
// its own, so that one that is slow, or ignores its context, does not hold Open past the end of its context.
//
// Every source of a session is about the one subject, the origin, which the scheduler introduces once. A source that
// writes nothing has no entry in the session's table. A new instance of a source (a changed LogSource.Instance) is a
// new stream of it: the scheduler removes the old source, which retires its entry, and adds the new one, with the line
// "restarted: <reason>" ahead of its first line. A source without an instance is pending, takes no slot and counts no
// failure. The summary, at most one in SummaryInterval, counts the sources that the catalog and the scheduler hold, and
// ready is reported once the sources that were given a slot at the start have opened, ended, failed or turned pending.
//
// The summary's Dropped is the sources that the resolver named for the session and the catalog does not hold because
// they were left out: a description beyond its bounds, a catalog that was full, a source that the scheduler had no room
// for, and those of the first listing past what is looked at (twice MaxCatalogSources). A source is counted once
// however often the resolver names it, and not once it is admitted or removed; those past the listing are not told
// apart and stay counted. A catalog's source whose new description or instance is refused goes on as it was and is not
// counted. The count holds sources and never lines, which a stream does not drop, and nothing of a read of rows. An id
// over its bound is told apart by its SHA-256. A session tells apart at most twice MaxCatalogSources of the sources
// that it left out: at one more it has lost the count, and its summaries have no Dropped, which says that it is not
// known, for the rest of the session.
//
// # Time
//
// Nothing here holds a ticker or polls. ReadSource runs in the goroutine of its caller. The Scheduler runs one
// goroutine for its loop, one for its sender and one for each source that is open, and every one of them ends when the
// context of Run does. The clock, the backoff and the jitter are injected (Clock, Config.Jitter), so a test drives them
// by hand. A call to the scheduler (Add, Remove, Want, SetLimit, Finish) honours its context in every wait, and once
// the loop has ended it returns ErrSchedulerEnded at once, before the sender has finished: the last report of the
// sender may be waiting for such a call. Run returns nil for a session that completed and sent all that it had, and the
// failure of the sender, or the cause that ended it, otherwise. The loop arms one one-shot deadline, with Clock.After,
// for the earliest of: the batch that is open (the
// Deadline of the Batcher), the next start that the opening pace allows, the next source that is due to reconnect, and
// the probe of an open breaker. It arms none while it has none of these, which an idle session does not. RealClock is
// the one use of time.After.
package logs
