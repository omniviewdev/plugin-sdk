package promql

// ErrorKind says what a refused answer means to the provider that decodes it, so that the provider picks the code that
// the host reads (the hub trusts only the gRPC code) without parsing a sentence.
type ErrorKind string

const (
	// InvalidQuery is an answer whose status is error and whose type is bad_data: the source says that the query is
	// wrong. A provider answers it with the code InvalidArgument.
	InvalidQuery ErrorKind = "invalidQuery"
	// Unavailable is an answer whose status is error for any other reason, and a body that is not an answer of the
	// Prometheus HTTP API at all. A provider answers it with the code Unavailable.
	Unavailable ErrorKind = "unavailable"
	// InvalidResult is an answer that cannot be a signal's: a scalar, a string, a native histogram, a result type that
	// the read does not ask for, or a sample that is not on the grid of the read. It is the source's answer that is
	// wrong for the read, so a provider answers it with the code Internal.
	InvalidResult ErrorKind = "invalidResult"
	// InvalidRequest is a Request that Decode cannot work from: the provider's own bug, so a provider answers it with
	// the code Internal.
	InvalidRequest ErrorKind = "invalidRequest"
)

// Error is a refusal of a Decode. Its sentence is written in this package. It holds no byte of the body, whose text
// is the source's and untrusted, so it may go into a log and to a window as it is.
type Error struct {
	// Kind says what the refusal means to the provider.
	Kind ErrorKind
	// Detail says in a sentence what was found wrong.
	Detail string
	// Err is the refusal of a frame builder that Detail is about, when there is one.
	Err error
}

// Error returns the sentence.
func (e *Error) Error() string { return "promql: " + e.Detail }

// Unwrap returns the builder's refusal, if the refusal came from one.
func (e *Error) Unwrap() error { return e.Err }

func refuse(kind ErrorKind, detail string) *Error {
	return &Error{Kind: kind, Detail: detail, Err: nil}
}

// malformed is the refusal of a body that is not a Prometheus answer.
func malformed() *Error {
	return refuse(Unavailable, "the body is not an answer of the Prometheus HTTP API")
}
