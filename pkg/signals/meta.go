package signals

import (
	"slices"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// ContractName is the name of the frame contract.
const ContractName = "omniview.signals.frame"

// The type version of the frame contract that this package reads and writes. A reader refuses a frame of another
// version. A later minor version widens what a reader accepts, and a major version is a new contract.
const (
	// VersionMajor is the major number of the type version.
	VersionMajor = 1
	// VersionMinor is the minor number of the type version.
	VersionMinor = 0
)

// Version is the type version of a frame, which is 1.0 in the contract ContractName.
type Version struct {
	Major int
	Minor int
}

// CurrentVersion returns the type version that this package reads and writes.
func CurrentVersion() Version { return Version{Major: VersionMajor, Minor: VersionMinor} }

// Meta is what a frame says about itself besides its fields. Every time in it is the source's own, and never the time
// that the host received the data.
type Meta struct {
	// Kind is what the frame holds.
	Kind Kind
	// Version is the type version of the frame. Validate accepts exactly CurrentVersion.
	Version Version
	// Source says where the data came from.
	Source Source
	// Subjects is the subject table: the entries of the frame's subjects. A query frame holds all that it uses and
	// the number of an entry is its position. A stream frame holds the entries that are new to its session.
	Subjects []SubjectEntry
	// Sources is the log source table, for the logs kind only, in the same way as Subjects.
	Sources []SourceEntry
	// Window is the range of a series that the query asked for, in microseconds. A series on a grid always has one.
	// Only a series frame has one.
	Window *Window
	// ObservedAt is when the source measured a series, in microseconds, and never the time the host received it. It
	// is optional and only a series frame has one. A numeric frame has the time of each row in a field.
	ObservedAt *int64
	// Status says what the source said of the read. A status that is not ok makes a frame that holds no data: no
	// rows and no fields.
	Status Status
	// Message is plain words that say why a status is not ok. It is at most MaxMessageBytes and only a frame whose
	// status is not ok has one.
	Message string
	// IdentityScope says what the source matched the subject by. Only a series frame and a numeric frame have one.
	IdentityScope IdentityScope
	// Truncated says what the provider or the host cut or changed, and why.
	Truncated Truncation
	// Seq is the sequence number of a stream frame in its session. A frame that has one is a stream frame, and
	// Validate takes the session's tables for it. A query frame has none.
	Seq *uint64
}

// Source is where the data of a frame came from. It is the finite metric package's MetricSourceRef, generalised.
type Source struct {
	// PluginID is the plugin that served the data.
	PluginID string
	// ConnectionID is the connection it was read through.
	ConnectionID string
	// ProviderID is the provider of the plugin that served it.
	ProviderID string
	// DatasourceUID is the id of the datasource, for a source that is not native.
	DatasourceUID string
	// DatasourceKind is the kind of the datasource, for a source that is not native.
	DatasourceKind string
	// Native is true for a source that the plugin reads from its own system, which has no datasource.
	Native bool
}

// Window is the range of a series in microseconds. Step is the distance of the points of a series on a grid, and it
// is zero off a grid. The time of the first point is at or after From and the time of the last is at or before To.
type Window struct {
	From int64
	To   int64
	Step int64
}

// Truncation says whether a bound cut or changed what a frame holds, and which. It has the shape of the graph's
// truncation of a read: Truncated is true exactly when Causes is not empty. A frame that is not truncated is the
// complete answer. The causes are in code order, and a cause is in the list once. No count goes with a cause.
type Truncation struct {
	// Truncated is true exactly when Causes is not empty.
	Truncated bool
	// Causes lists every bound that cut or changed something, and no other.
	Causes []Cause
}

// Cut returns the truncation by the causes: not truncated when there are none. The causes of the result are in code
// order and each is in it once, whatever the order and the repeats of the argument.
func Cut(causes ...Cause) Truncation {
	if len(causes) == 0 {
		return Truncation{}
	}
	kept := slices.Clone(causes)
	slices.SortStableFunc(kept, func(a, b Cause) int { return a.Code() - b.Code() })
	return Truncation{Truncated: true, Causes: slices.Compact(kept)}
}

// SubjectEntry is an entry of the subject table. It names a resource, or a connection, that the rows of a frame are
// about, in the way that the graph names it, and says which plugin owns it.
type SubjectEntry struct {
	// N is the number of the entry, which a row of a subject field holds. The number of an entry of a query frame is
	// its position. The numbers of a stream frame's entries follow each other from the session's counter, and a
	// number is never reused.
	N uint32
	// PluginID is the id of the plugin that owns the subject.
	PluginID string
	// Subject is the resource, the part of it, and the route that reaches it, or the connection alone.
	Subject resourcev2.Subject
	// AddressKey is resourcev2.AddressKey of the address of the subject's reference, and the empty text for a
	// connection-wide subject, which has none. The builder computes it, and Validate refuses an entry whose key is not
	// the one that its address has.
	AddressKey string
}

// SourceEntry is an entry of the log source table: one source of log lines, and the instance of it that a number
// stands for.
type SourceEntry struct {
	// N is the number of the entry, which a row of a source field holds. It is numbered as the entries of the subject
	// table are.
	N uint32
	// ID is the id of the source in its plugin, which is opaque to the host. It is not empty.
	ID string
	// Subject is the number of the entry of the subject table that the source's lines are about.
	Subject uint32
	// Labels describe the source. A key is at most MaxSourceLabelKeyBytes and a value MaxSourceLabelValueBytes.
	Labels []Label
	// TimesAreSource is true when the times of the source's lines are when the source wrote them, and false when they
	// are when the provider read them.
	TimesAreSource bool
}

// Label is one key and value of the labels of a field or of a log source.
type Label struct {
	Key   string
	Value string
}

// Tables answers, for a stream frame, which entries of its tables its session already holds. A stream frame holds the
// entries that are new to the session, and its rows may name one of those or one of the session's. The session
// implements it over its own tables, so that a frame is checked without being copied into them, and adds the frame's
// entries afterwards.
type Tables interface {
	// HasSubject reports whether the session holds the subject numbered n.
	HasSubject(n uint32) bool
	// HasSource reports whether the session holds the log source numbered n.
	HasSource(n uint32) bool
}
