package signals

import "context"

// Provider is what answers the host's reads of signals: it says what it serves for a connection, and it answers a query
// with frames. A provider that has no history, or no logs, has no descriptor of that kind, and the host never asks it
// for one.
//
// Provider has two calls, and a provider that has only them is complete: the host polls it, which gives its series and
// numeric signals live values and current values, and it reads its logs and events by rows. What more a provider does
// is an optional half, an interface of its own that a provider implements when it has it. Streamer serves a signal live
// through Open (a Descriptor says so with Stream), and the server of a provider that lacks it answers Unimplemented,
// which the host reads as unsupported. Configurer is the other optional half: the settings of the datasources of a
// connection. A member that is added to a type here is a member that the wire must carry, so a type holds only what the
// host's reads need. The wire is not in this package: the gRPC service, its server and its client belong to
// pkg/signals/plugin, which a frame never depends on.
//
// A provider keeps the contract of the frame. Every frame that it returns is one that Validate accepts, and the host
// runs Validate again on each, on the response (QueryResponse.Validate) and on the request's terms. A provider honours
// the context's cancellation and the request's Deadline: at the deadline it returns the frames that it has, and a
// status of failed for the rest.
//
// A provider that cannot answer returns an error of a kind that the host tells apart: Unsupported, NotFound, Invalid,
// Unavailable, DeadlineExceeded or TooLarge, each made from its own cause. The transport sends the code of the kind
// and a sentence of the SDK, and never the text of the cause, which stays with the provider. Any other error is a
// failure of the provider.
type Provider interface {
	// Describe returns the signals that the provider serves for the connection of the request. The catalog is valid
	// (Catalog.Validate). A host may call it often and cache it, and drops what it holds when Epoch changes. It does not
	// fail because a source of the provider, a datasource among them, is unreachable or misconfigured.
	Describe(ctx context.Context, request DescribeRequest) (Catalog, error)
	// Query returns the frames that answer the request, which is valid (QueryRequest.Validate). Every pair of a subject
	// and a signal of the request is answered with a value or with a status, never with a value that stands for one.
	Query(ctx context.Context, request QueryRequest) (QueryResponse, error)
}
