package hostgraph

import (
	"context"
	"errors"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// Client reads the host's graph over a gRPC connection to the host's HostGraph service. It implements [Service].
// A plugin does not make one: it reads through the process-scoped [Binding], which makes one when the host binds. A
// test makes one over its own connection (hostgraphtest does).
type Client struct {
	rpc pb.HostGraphClient
}

var _ Service = (*Client)(nil)

// NewClient returns a client of the HostGraph service on conn.
func NewClient(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: pb.NewHostGraphClient(conn)}
}

type requestOf interface{ validate() error }

// infallible makes an encoder of a request that cannot fail into one that can.
func infallible[R, W any](encode func(R) W) func(R) (W, error) {
	return func(request R) (W, error) { return encode(request), nil }
}

// invoke checks a request, sends it and holds the answer to the contract.
func invoke[R requestOf, W proto.Message, V, A any](
	ctx context.Context, request R, encode func(R) (W, error),
	rpc func(context.Context, W, ...grpc.CallOption) (V, error), decode func(V) (A, error),
) (A, error) {
	var none A
	if err := request.validate(); err != nil {
		return none, err
	}
	message, err := encode(request)
	if err != nil {
		return none, requestError(err)
	}
	if err = sized(message); err != nil {
		return none, err
	}
	reply, err := rpc(ctx, message)
	if err != nil {
		return none, errorOf(ctx, err)
	}
	answer, err := decode(reply)
	if err != nil {
		return none, answerError(err)
	}
	return answer, nil
}

// Info implements [Service].
func (c *Client) Info(ctx context.Context, request InfoRequest) (Info, error) {
	return invoke(ctx, request, infallible(InfoRequest.proto), c.rpc.Info, infoFrom)
}

// Neighbourhood implements [Service].
func (c *Client) Neighbourhood(ctx context.Context, request NeighbourhoodRequest) (Neighbourhood, error) {
	decode := func(reply *pb.NeighbourhoodResponse) (Neighbourhood, error) {
		if request.Counts && reply.GetCounts() == nil && len(reply.GetNodes()) > 0 && !reply.GetNodes()[0].GetUnresolved() {
			return Neighbourhood{}, wireError("missing first-hop counts")
		}
		return neighbourhoodFrom(reply)
	}
	return invoke(ctx, request, infallible(NeighbourhoodRequest.proto), c.rpc.Neighbourhood, decode)
}

// History implements [Service].
func (c *Client) History(ctx context.Context, request HistoryRequest) (HistoryResult, error) {
	decode := func(reply *pb.HistoryResponse) (HistoryResult, error) {
		if request.Count != (reply.GetCount() != nil) || request.Count && len(reply.GetVersions()) != 0 {
			return HistoryResult{}, wireError("history did not answer the requested form")
		}
		return historyResultFrom(reply)
	}
	return invoke(ctx, request, infallible(HistoryRequest.proto), c.rpc.History, decode)
}

// Changes implements [Service].
func (c *Client) Changes(ctx context.Context, request ChangesRequest) (Changes, error) {
	return invoke(ctx, request, ChangesRequest.proto, c.rpc.Changes, changesFrom)
}

// Find implements [Service].
func (c *Client) Find(ctx context.Context, request FindRequest) (Matches, error) {
	return invoke(ctx, request, infallible(FindRequest.proto), c.rpc.Find, matchesFrom)
}

// Path implements [Service].
func (c *Client) Path(ctx context.Context, request PathRequest) (Path, error) {
	return invoke(ctx, request, infallible(PathRequest.proto), c.rpc.Path, pathFrom)
}

// Diff implements [Service].
func (c *Client) Diff(ctx context.Context, request DiffRequest) (Changes, error) {
	return invoke(ctx, request, infallible(DiffRequest.proto), c.rpc.Diff, changesFrom)
}

// Explain implements [Service].
func (c *Client) Explain(ctx context.Context, request ExplainRequest) (Explanation, error) {
	return invoke(ctx, request, infallible(ExplainRequest.proto), c.rpc.Explain, explanationFrom)
}

// Coverage implements [Service].
func (c *Client) Coverage(ctx context.Context, request CoverageRequest) (CoverageResult, error) {
	return invoke(ctx, request, infallible(CoverageRequest.proto), c.rpc.Coverage, coverageResultFrom)
}

// Catalog implements [Service].
func (c *Client) Catalog(ctx context.Context, request CatalogRequest) (CatalogResult, error) {
	return invoke(ctx, request, infallible(CatalogRequest.proto), c.rpc.Catalog, catalogResultFrom)
}

// ActionRuns implements [Service].
func (c *Client) ActionRuns(ctx context.Context, request ActionRunsRequest) (ActionRunsResult, error) {
	return invoke(ctx, request, infallible(ActionRunsRequest.proto), c.rpc.ActionRuns, actionRunsResultFrom)
}

// Watch implements [Service]. It returns once the host has taken the watch, so that a refusal (a connection the plugin
// may not read, a limit of watches) is the error of this call and not the first error of Recv.
func (c *Client) Watch(ctx context.Context, request WatchRequest) (Stream, error) {
	if err := request.validate(); err != nil {
		return nil, err
	}
	message, err := request.proto()
	if err != nil {
		return nil, requestError(err)
	}
	if err = sized(message); err != nil {
		return nil, err
	}
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := c.rpc.Watch(streamCtx, message)
	if err == nil {
		err = taken(stream)
	}
	if err != nil {
		cancel()
		return nil, errorOf(ctx, err)
	}
	return &watchStream{ctx: streamCtx, stream: stream, cancel: cancel}, nil
}

// taken waits for the host to say that it holds the watch. The host sends a header once it does, and ends the call with
// the status of a refusal before: Recv then says why.
func taken(stream pb.HostGraph_WatchClient) error {
	header, err := stream.Header()
	if err != nil || len(header.Get(watchTakenHeader)) != 0 {
		return err
	}
	if _, err = stream.Recv(); err != nil {
		return err
	}
	return errors.New("the host sent a delta before it took the watch")
}

type watchStream struct {
	ctx    context.Context //nolint:containedctx // The context of the watch names the error of a Recv that it ended.
	stream pb.HostGraph_WatchClient
	cancel context.CancelFunc
}

// Recv implements [Stream].
func (s *watchStream) Recv() (Delta, error) {
	message, err := s.stream.Recv()
	if err != nil {
		// Map the original failure before cancelling our own context.
		defer s.cancel()
		if errors.Is(err, io.EOF) {
			return Delta{}, io.EOF
		}
		return Delta{}, errorOf(s.ctx, err)
	}
	delta, err := deltaFrom(message)
	if err != nil {
		s.cancel()
		return Delta{}, answerError(err)
	}
	return delta, nil
}

// Close implements [Stream].
func (s *watchStream) Close() error {
	s.cancel()
	return nil
}
