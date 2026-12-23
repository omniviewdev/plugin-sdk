package signalsplugin

import (
	"context"
	"sync"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// Client is the provider that a host holds of a plugin that serves the signals service. It reads what the plugin sends
// as untrusted: the bytes are admitted against the caps before they are decoded, the decoded value is checked after
// it, and a failure of the plugin reaches the caller as a gRPC code and a sentence of this SDK, so that the hub reads
// the code and no text of the plugin is ever shown.
//
// A call carries what the caller's context says of its lifetime and its trace ids, and none of its values: no
// plugin context, no outgoing metadata, no baggage, no trace state.
type Client struct {
	client signalspb.SignalsPluginClient

	// root is the context that the client's stream is made from, and the end of it ends the stream: Close ends it. It
	// holds no value and no deadline of anyone's, for the reason that a stream is the plugin's and not a caller's.
	root context.Context
	stop context.CancelCauseFunc

	// sinks is the context of the last report of each session, which Close ends when its own context ends.
	sinks    context.Context
	endSinks context.CancelFunc

	// life counts the goroutines of the client (running: the reader and the writer of each stream, and the delivery of
	// each session) and those of them that are in a call of a sink's (sinking). Close waits on cond for them.
	life    sync.Mutex
	cond    *sync.Cond
	running int
	sinking int

	// configures is what the plugin's catalogs have said of Configure.
	configures atomic.Int32
	// evaluates is set once a catalog of the plugin has listed an evaluator.
	evaluates atomic.Bool

	mu  sync.Mutex
	mux *clientMux
	// held is every session that holds a place: from its open until it has left its stream and its sink has had the
	// last of it. A stream that ends does not free the places of its sessions that are still being delivered, so the
	// sessions of a plugin are bounded however its streams end.
	held map[*clientSession]struct{}

	// The seams of the tests of this package, nil outside them: hookStream runs when Open has its stream and before it
	// opens the session on it, and hookIssued when a session has its number and before its open is sent.
	hookStream func()
	hookIssued func(id uint64)
}

var _ signals.Provider = (*Client)(nil)

// NewClient returns the client of the signals service on a connection.
func NewClient(conn grpc.ClientConnInterface) *Client {
	root, stop := context.WithCancelCause(context.Background())
	c := &Client{
		client: signalspb.NewSignalsPluginClient(conn), root: root, stop: stop, held: map[*clientSession]struct{}{},
	}
	c.sinks, c.endSinks = context.WithCancel(context.Background())
	c.cond = sync.NewCond(&c.life)
	return c
}

// options are those of a call that reads its reply through the codec.
func options(reply *replyCodec) []grpc.CallOption {
	return append(callOptions(), grpc.ForceCodecV2(reply))
}

// Describe asks the plugin for its signals for a connection, and returns the catalog that passes Catalog.Validate.
func (c *Client) Describe(ctx context.Context, request signals.DescribeRequest) (signals.Catalog, error) {
	if err := request.Validate(); err != nil {
		return signals.Catalog{}, requestRefused(err)
	}
	reply := &replyCodec{}
	out, err := c.client.Describe(callContext(ctx), request.ToProto(), options(reply)...)
	if err != nil {
		return signals.Catalog{}, callStatus(err)
	}
	if reply.err != nil {
		return signals.Catalog{}, answerRefused(reply.err)
	}
	catalog, err := signals.CatalogFromProto(out)
	if err == nil {
		c.heard(catalog.Configure)
		// One connection that lists an evaluator says that the plugin reads a datasource: one with none says nothing.
		if len(catalog.Evaluators) > 0 {
			c.evaluates.Store(true)
		}
		err = catalog.Validate()
	}
	if err != nil {
		return signals.Catalog{}, answerRefused(err)
	}
	return catalog, nil
}

// Query asks the plugin for the frames that answer a read, and returns the response that passes QueryResponse.Validate.
//
// A request that names a datasource is sent only to a plugin whose catalog has listed an evaluator: one built before
// the member would answer from whatever it has. Such a call is answered here with Unimplemented. A client that has
// heard of no evaluator reads the catalog of the connection first.
func (c *Client) Query(ctx context.Context, request signals.QueryRequest) (signals.QueryResponse, error) {
	if err := request.Validate(); err != nil {
		return signals.QueryResponse{}, requestRefused(err)
	}
	if request.Datasource != "" && !c.evaluates.Load() {
		if _, err := c.Describe(ctx, signals.DescribeRequest{Connection: request.Connection}); err != nil {
			return signals.QueryResponse{}, err
		}
		if !c.evaluates.Load() {
			return signals.QueryResponse{}, status.Error(codes.Unimplemented, signals.FailUnsupported.Sentence())
		}
	}
	reply := &replyCodec{}
	out, err := c.client.Query(callContext(ctx), request.ToProto(), options(reply)...)
	if err != nil {
		return signals.QueryResponse{}, callStatus(err)
	}
	if reply.err != nil {
		return signals.QueryResponse{}, answerRefused(reply.err)
	}
	response, err := signals.QueryResponseFromProto(out)
	if err == nil {
		err = response.Validate()
	}
	if err != nil {
		return signals.QueryResponse{}, answerRefused(err)
	}
	return response, nil
}
