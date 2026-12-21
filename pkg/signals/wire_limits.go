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
	// MaxResponseFrames bounds the frames of one response. A full query has MaxSubjects subjects and MaxSignals signals,
	// and answers each pair with a frame or with a few series, so this is twice the pairs. Only a response of tiny
	// frames reaches it, because the frames together hold at most MaxResponseBytes. It is this package's own cap.
	MaxResponseFrames = 2 * MaxSubjects * MaxSignals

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
	// maxWireNodes bounds the messages of one message of the wire, the root and every message inside it. A full answer
	// of one series for each pair of 256 subjects and 32 signals holds about 120,000.
	maxWireNodes = 1 << 18
	// maxWireElements bounds the elements of every list of numbers of one message together. A response holds at most
	// MaxResponseBytes, and its smallest element is a code of two bytes.
	maxWireElements = MaxResponseBytes / codeWidth
	// maxSubjectWireBytes is the most bytes that the message of a subject holds on the wire: its texts, which
	// MaxSubjectEntryBytes bounds, and the tags and lengths of its parts and of its scope entries.
	maxSubjectWireBytes = MaxSubjectEntryBytes + 1<<10
	// maxAddressKeyWireBytes bounds the address key of a subject table entry, which is a JSON array of the texts of its
	// address. A reader recomputes the key and refuses an entry whose key is not the one that its address has, so a key
	// that is longer than any address can make is never right.
	maxAddressKeyWireBytes = 6 * MaxSubjectEntryBytes
)
