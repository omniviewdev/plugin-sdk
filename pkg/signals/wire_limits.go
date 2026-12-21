package signals

// Caps of the signals wire, the messages of proto/v1/signals/signals.proto and of the frames in them. They are kept
// apart from the caps of a single frame in limits.go, whose cap table test reads that file and holds a row for each of
// its constants. Every list, text and count that crosses the wire is bounded by a cap, and admission (AdmitWire) reads
// the cap before a generated decoder allocates for what it bounds.
const (
	// MaxWireMessageBytes bounds one message of the signals service as it travels: a request, a response, one message of
	// a stream. A frame holds at most MaxResponseBytes, and a megabyte more is what the message holds beyond its frames:
	// the tags and the lengths of its fields, and the tables and the texts of a request. It is the receive cap of a call,
	// and the first thing that admission checks. It is this package's own cap.
	MaxWireMessageBytes = MaxResponseBytes + 1<<20
	// MaxResponseFrames bounds the frames of one response: one for each series that a subject and a signal may have. It
	// is the bound that the hub enforces (maxFrames of backend/pkg/signals), so the sender's Validate, the raw wire and
	// the hub hold one number. A response of tiny frames reaches it, and the budgets below, which Validate holds too,
	// bound what it may cost a decoder. It is this package's own cap.
	MaxResponseFrames = MaxSubjects * MaxSignals * MaxSeriesPerSubject

	// MaxSubjectScope bounds the scope entries of the address of a subject: the dimensions that name a resource. It is
	// this package's own cap, and Validate refuses a subject over it.
	MaxSubjectScope = 16
	// MaxSubjectEntryBytes bounds the text of one subject: every text of its route, its address and its part, added up
	// as the size of a subject table entry counts them without the address key. The table of a session is bounded in
	// entries and a frame in bytes, and one entry holds about 10 KB at most. It is this package's own cap, and Validate
	// refuses a subject over it.
	MaxSubjectEntryBytes = 16 << 10
)

// The budgets of what admission reads while it reads it. A message that is under every cap of its parts may still hold
// more messages and more numbers than any answer has a use of, and each costs a generated decoder an allocation.
const (
	// messageHeaderBytes is what the smallest generated message takes: the state of the runtime, the cached size and the
	// unknown fields. A test holds it to the type.
	messageHeaderBytes = 40
	// maxWireStructBytes bounds what the messages of one message of the wire cost a decoder and a conversion: each
	// message at a lower bound of its generated type, and each slot of a list at a lower bound of its pointer and of the
	// value that the conversion makes (wireMessage.cost and slot). It is the bound that binds a flood of the smallest
	// frames, which are a few bytes each on the wire and about 400 in memory, long before MaxResponseFrames. Validate
	// holds a response to it too (frameStructCost counts what ToProto makes), so that what the sender accepts is what
	// admission admits. The most that a response admitted by it costs is this and maxWireDecodedBytes together.
	maxWireStructBytes = 64 << 20
	// maxWireDecodedBytes bounds what a decoder of the runtime allocates for the texts and the numbers of one message:
	// the bytes of the texts, and for each element of a list of numbers the width of its Go type, whatever bytes it took
	// on the wire. A frame that Validate accepts holds at most MaxResponseBytes, as Size counts it, and no element is
	// more than twice as wide decoded as Size counts it (a code is two bytes there and four here), so it is twice that.
	maxWireDecodedBytes = 2 * MaxResponseBytes
	// maxSubjectWireBytes is the most bytes that the message of a subject holds on the wire: its texts, which
	// MaxSubjectEntryBytes bounds, and the tags and lengths of its parts and of its scope entries.
	maxSubjectWireBytes = MaxSubjectEntryBytes + 1<<10
	// maxAddressKeyWireBytes bounds the address key of a subject table entry, which is a JSON array of the texts of its
	// address. A reader recomputes the key and refuses an entry whose key is not the one that its address has, so a key
	// that is longer than any address can make is never right.
	maxAddressKeyWireBytes = 6 * MaxSubjectEntryBytes
)
