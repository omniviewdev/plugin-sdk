// Package signals is the one data shape of metrics, logs and events: the Frame. A provider makes frames with a
// builder, the host checks every frame that a plugin sends with Validate, and everything that reads signals reads
// frames. The contract is named "omniview.signals.frame", at type version 1.0.
//
// # The frame
//
// A frame is a list of fields of equal length, and what the frame says of itself. Rows are aligned by index: row i
// is element i of every field. A field holds its values in one typed column, and the same bytes travel on the wire,
// so encoding a frame copies nothing. There are four kinds, and a kind fixes the fields of its frames, in order, with
// their types:
//
//   - series: time and a value, one frame for each series. A series is on a grid when its window has a step, and then
//     the time of row i is From + i*Step and the frame holds no time for a point. Off a grid, the times are the
//     source's own and strictly ascend. A gap is a null in the value, never a dropped point and never zero.
//   - numeric: subject, value, status and observed time, a row for each subject, for current values. A row has a value
//     exactly when its status is ok.
//   - logs: time, body, severity, source, origin and replay. A body is held to the log body rule (logbody.go): it is
//     UTF-8 and keeps a tab and the colour sequences of a list, and holds no other control character, escape
//     sequence or format character. A builder repairs a body to the rule, and Validate refuses a frame whose body
//     breaks it, whoever made the frame (RuleLogBody). A time of zero is a line that has none, such as a continuation
//     piece of a long line.
//   - events: time, last, severity, reason, message, subject, count, id and origin, newest first, an id for each event.
//
// A time is int64 microseconds since the Unix epoch, UTC. An int or a time is within MaxSafeInt, so that a window needs
// no big integers. A number is finite: a missing value is a null, and NaN and infinity are refused. Unit and labels
// belong to the value field. The name of the value field of a series or a numeric frame is the id of its signal.
//
// A frame of a status other than ok holds no data: its kind, its status, an optional message and no fields. An answer
// that holds nothing is a frame with its fields and no rows. A provider error is a status, never a frame of zeros.
//
// A provider says how it failed with a typed error, such as Unavailable or Unsupported (see ProviderErrorKind), and
// nothing else of the error reaches the host. When the source answers that the credential is not accepted or may not
// read this (an HTTP 401 or 403), return Denied: a person is told that access was denied. Unsupported is for what the
// provider does not serve at all, and Unavailable for a source that could not be reached.
//
// # Tables
//
// A frame names subjects and, for logs, log sources by number. A query frame is self-contained: it holds the entries
// of every number that its rows name, and the number of an entry is its position. A stream frame, which has a Seq,
// holds only the entries that are new to its session, numbered from the session's counter, and a number is never
// reused. Validate takes a Tables, which answers for the session, and a stream frame is not checked without one. A
// subject is a resourcev2.Subject: a route and a resource and an optional part of it, or a connection and no resource.
//
// # Nulls, strings and text
//
// A validity bit set says which rows have a value, and nil says that all do. A null holds the zero value in its place,
// so that frames that hold the same data hold the same bytes. A string column is one blob and the offsets of its
// values, and Bytes returns a value as a view. The text that travels as a protobuf string, which is the meta, the
// names, the labels and the tables, is UTF-8 and holds no control character, no format character and no line or
// paragraph separator (the text rule of text.go): the builder repairs it and Validate refuses it, by the rule of the
// kind of text it is. The values of a string column are bytes, and nothing here scans them: the window's encoder
// replaces what is not UTF-8, and a log line is as the source wrote it.
//
// # The builder and Validate
//
// NewGridSeries, NewSeries, NewNumeric, NewLogs and NewEvents make frames. A builder repairs what it can and says
// what it did in the frame's Truncated: a text that is not UTF-8, or that holds a character that the text rule refuses,
// has each such byte or character replaced by U+FFFD, a value over its cap is cut with the
// marker "…", and a row beyond a cap on rows or bytes is not added. It refuses what it cannot represent. The first
// refusal is remembered, so appending needs no check, and Frame returns it. A built frame is immutable by convention:
// no method changes it, and a frame may be shared between readers.
//
// Validate checks a frame against every rule of the contract: the frame's meta, its caps, its fields, its tables and
// the rules of its kind. The refusal is an *Error with the rule that was broken, the role of the field and the row. It
// holds only sentences of this package, and never a byte of the text that a plugin sent, so it may go into a log, to a
// window and to an agent as it is. The caps are the constants of limits.go.
//
// A series with a connection-wide subject is checked with no allocation, whatever its length, and a resource that is a
// subject costs the computation of its address key once. The check of a numeric frame and of an events frame makes one
// table, for the most rows there can be.
//
// # Providers
//
// A provider is what answers the host's reads of signals, and the Provider interface has two calls. Describe returns a
// Catalog, the Descriptors of the signals that the provider serves for one connection: the id and the kind of each, its
// unit, the subjects that it applies to, the quickest that the host may read it again (MinInterval) and, for the
// recipe of an owner, a Recipe that the host carries and never reads. A descriptor of logs may say the Dimensions and
// the Options that a view offers. A Catalog may also list Evaluators, what evaluates the recipes of other plugins: a
// query to one carries the recipes of some of its signals and names the evaluator's datasource
// (QueryRequest.Datasource). Query takes a QueryRequest, which names up to
// MaxSubjects subjects, up to MaxSignals signals and one ReadWindow: a current read, a range or a read of rows. It
// returns a QueryResponse, which holds frames. Each of these types has a Validate that refuses by the same *Error and
// Rule as a frame, so a provider's tests see what the host sees, and each cap of it is a constant of limits.go.
//
// An id is one or more words that dots separate, each of a lowercase letter and then lowercase letters, digits and
// underscores (cpu, cpu.usage, pod.memory_working_set), in at most MaxNameBytes. It is checked where it is declared and
// where it is asked for, in a descriptor, in a query and in the opening of a session, and not on the name of a frame's
// field, which keeps its own rules. A descriptor says with Stream that the provider serves its signal live.
//
// # Live sessions
//
// A provider that serves a signal live implements Streamer, whose Open takes an OpenRequest and a Sink and returns a
// Session. The request names one origin, the one logs or events signal, the Selection of sources that stream, how far
// back it reads and whether it follows. A session answers for one signal, because a logs frame and an events frame
// carry no signal id. The sink is where the provider puts what it sends, from one sender: the stream frames of the
// session, which Send holds until the session has credit for them, so that a host that stops reading stops the readers
// and no line is dropped in the plugin, and the reports (SessionEvent) of a source's state, of the counts of the
// catalog, of the entries of the session's tables that are retired, and of the end. The numbers of a stream frame, its
// Seq and the first number of a new subject and of a new log source, come from the sink (Next). A session holds at
// most MaxSessionTableEntries entries of each table, and retires entries to go on, and a number is never reused. Once
// a session has ended every call returns ErrSessionEnded. The session takes the host's calls: Update of the selection,
// whose limit of zero keeps the limit that the session has, a page of the sources (ListSources) and a page of the
// values of a facet (ListFacetValues), and Close. An acknowledgement is flow credit, which the transport keeps, and a
// provider never sees one. The caps of a session are the constants of stream_limits.go, which give each constant of
// logs v2 that they equal.
//
// These are Go types, with a Validate for each that refuses by the same *Error and Rule as a frame. The gRPC service
// that carries them, its server and its client are not in this package: they belong to pkg/signals/plugin, which a
// frame never depends on. What this package holds of the service is the conversions of its messages and the admission
// of their bytes, described under "The service wire".
//
// # Settings
//
// A provider with datasources implements Configurer, whose one call takes a ConfigureRequest that holds exactly one
// operation: the Form of the settings, the list, the save or the removal of a datasource, a test of one, the values of
// a label (DiscoverRequest, with the bounds of the finite discovery of the metric package) and the preview of a recipe,
// answered with frames under the caps of a query. No type of it holds a secret, and there is no type of a setting that
// is one: a datasource that needs a credential names the slot of the plugin that it uses (Datasource.CredentialSlot),
// the host binds a credential to that slot of the connection through the credential service and the provider reads it
// with credential.SourceFor in the client that it makes for the connection. A name or a value that looks like a
// credential is refused in both directions, because everything that is saved is echoed by List. Save, Test, Preview and
// Discover are actions that a person confirms: a host never exposes them to a plugin's pages or to an agent
// (Configurer says why, and what a provider keeps). A value is held to the form (Form.Check) before it reaches the
// provider, and a refusal holds a position and never a text. The caps are the constants of configure_limits.go.
// Configure ends and changes no live session: a session keeps the settings that it was opened with.
//
// # The service wire
//
// The messages of the provider are in proto/v1/signals/signals.proto: the service SignalsPlugin, whose Describe, Query
// and Configure are unary and whose Open is one stream for every session of a plugin, and their messages. Each type has
// a ToProto and a From function (DescribeRequestFromProto, CatalogFromProto, QueryRequestFromProto,
// ConfigureRequestFromProto, ConfigureResponseFromProto,
// QueryResponseFromProto, OpenRequestFromProto, SelectionFromProto, SelectionResultFromProto,
// SourcesRequestFromProto, SourcePageFromProto,
// FacetValuesRequestFromProto, FacetValuePageFromProto and SessionEventFromProto), under the rules of the frame's:
// ToProto shares what it can and makes a message of any value, a From checks every count against its cap before it
// allocates and refuses by RuleWire, none runs Validate, and a word that a newer version adds is kept as no word. The
// numbers that frame a stream (the session, the call and the acknowledgement) are the transport's, and the messages
// that hold them, OpenInput and OpenOutput, are read by the transport.
//
// A generated decoder allocates for every element that it reads, so the caps are enforced first, on the raw bytes.
// AdmitWire walks the bytes of a message once, allocates nothing, and refuses by RuleWire a list, a text or a message
// that is over its cap, a field of the wrong type, a singular field or a oneof that holds more than it may, a message
// that holds more messages or numbers than any answer has a use of, and texts that together are over the bytes that a
// selection, a catalog or the recipes of a query may hold. What the host sends is read strictly, so that a field that
// this version does not know is refused and a host sets a new field only for a plugin that announced it, and what a
// plugin sends is read leniently, so that it may add one at any time. The tables that it reads are in wire_tables.go
// and the caps of the wire that are this package's own are in wire_limits.go. A subject has its own caps,
// MaxSubjectScope and MaxSubjectEntryBytes, which Validate holds too, because the resource identity bounds an address
// only by 32 MiB. The service carries no principal, no credential and no text of a provider's that the host shows as
// a sentence: a failure is a gRPC code. The golden files of the messages are in testdata/wire.
//
// # The wire
//
// A frame has two wire forms, which carry the same things in the same shape. Between a plugin and the host it is a
// protobuf message of package proto/v1/signals (omniview.sdk.signals.v1), which holds messages only: Frame.ToProto
// writes it and FromProto reads it. A column travels as the frame holds it, and ToProto and FromProto share the
// slices of the numbers, the ints, the blobs, the offsets, the bit sets and the refs and copy none of them. Two
// columns are converted and made once, whatever the rows: the times of a field that is not on a grid, which travel as
// steps from the time before them, and the codes of an enum field, which are uint32 on the wire and uint16 in a frame.
// A series on a grid has no time column, only its start and its step. From the host to a window it is columnar JSON
// that Frame.AppendJSON writes and FromJSON reads, which json.go describes, and in which a log line costs the bytes
// that it has.
//
// Both decoders read data from another process. They check every count, length and offset against the caps of
// limits.go before they allocate for it, so that a message that says that it has 2^31 rows costs nothing, they check
// that every column has as many values as the frame has rows, and they refuse with an *Error, whose rule is RuleWire
// for a message or a document that is not a frame at all. Neither runs Validate, because a stream frame is checked
// with the tables of its session, which a decoder does not have: the host decodes and then calls Validate, and a frame
// that Validate accepts goes to either wire and comes back the same. A word that a newer version adds is kept as no
// word, and an enum code as it came, so that Validate refuses the frame and nothing reads it as a known value.
//
// The files in testdata/golden are three for each of the frames that the tests write: a frame of each kind, an empty
// frame of each kind, a read that holds no data for each status that says so, a truncated frame and a stream frame.
// <name>.pb is the deterministic message, <name>.json is the window JSON, and <name>.values.json is a plain listing of
// what a window shows, which a reader in another language compares what it decoded with.
package signals
