package signals

import "context"

// Provider is what answers the host's reads of signals: it says what it serves for a connection, and it answers a query
// with frames. A provider that has no history, or no logs, has no descriptor of that kind, and the host never asks it
// for one.
//
// These are the Go types of the contract and nothing more. This package has no wire for them: no protobuf message, no
// service, no capability and no JSON form, and a provider of another process is not reachable through it. The wire is
// added by the step that moves the provider contract to it (S2), which extends Descriptor, QueryRequest and the other
// types in place, adds Configure and the stream (Open), and writes the client and the server of Provider. A member that
// is added here is a member that the wire must carry, so a type holds only what the host's reads need.
//
// A provider keeps the contract of the frame. Every frame that it returns is one that Validate accepts, and the host
// runs Validate again on each, on the response (QueryResponse.Validate) and on the request's terms. A provider honours
// the context's cancellation and the request's Deadline: at the deadline it returns the frames that it has, and a
// status of failed for the rest.
type Provider interface {
	// Describe returns the signals that the provider serves for the connection of the request. The catalog is valid
	// (Catalog.Validate). A host may call it often and cache it, and drops what it holds when Epoch changes.
	Describe(ctx context.Context, request DescribeRequest) (Catalog, error)
	// Query returns the frames that answer the request, which is valid (QueryRequest.Validate). Every pair of a subject
	// and a signal of the request is answered with a value or with a status, never with a value that stands for one.
	Query(ctx context.Context, request QueryRequest) (QueryResponse, error)
}
