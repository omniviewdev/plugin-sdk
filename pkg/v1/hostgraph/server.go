package hostgraph

import (
	"context"
	"errors"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// RegisterServer serves service as the HostGraph service of one plugin process. The host reaches it through
// ServeHostGraph of the lifecycle package, which calls it for the server it hands the plugin over the broker. Every
// request is decoded and held to the bounds of this package before service sees it, and every error of service reaches
// the plugin as the code of a reviewed class (see [Service] and the package documentation); the text of an error that
// service did not classify never does. Call the returned function before draining the server to end active watches
// with EOF and refuse new ones.
//
// A host that audits or charges every call, or bounds the size of a message, sets interceptors and a receive bound on
// the gRPC server that carries the service (ServeHostGraph takes them as options). The interceptors run before the
// decoding and the checking above, and see the status of a call that the SDK refused as invalid.
func RegisterServer(reg grpc.ServiceRegistrar, service Service) func() {
	lifetime, retire := context.WithCancel(context.Background())
	pb.RegisterHostGraphServer(reg, &graphServer{service: service, lifetime: lifetime})
	return retire
}

// watchTakenHeader is the header the host sends once it holds a watch.
const watchTakenHeader = "omniview-hostgraph-watch"

type graphServer struct {
	pb.UnimplementedHostGraphServer
	service  Service
	lifetime context.Context //nolint:containedctx // Process lifetime, independent of the binding and RPC contexts.
}

// serve decodes a request, holds it to the contract, asks the service and encodes its answer. The size of the whole
// request is held first, before anything is decoded.
func serve[W proto.Message, R requestOf, A, V any](
	ctx context.Context,
	message W,
	decode func(W) (R, error),
	ask func(context.Context, R) (A, error),
	encode func(A) V,
) (V, error) {
	var none V
	if err := sized(message); err != nil {
		return none, statusOf(err)
	}
	request, err := decode(message)
	if err != nil {
		return none, statusOf(requestError(err))
	}
	if err = request.validate(); err != nil {
		return none, statusOf(err)
	}
	answer, err := ask(ctx, request)
	if err != nil {
		return none, statusOf(err)
	}
	return encode(answer), nil
}

// decoded makes a decoder that cannot fail into one that can.
func decoded[W, R any](decode func(W) R) func(W) (R, error) {
	return func(message W) (R, error) { return decode(message), nil }
}

func (s *graphServer) Info(ctx context.Context, message *pb.InfoRequest) (*pb.InfoResponse, error) {
	return serve(ctx, message, decoded(infoRequestFrom), s.service.Info, Info.proto)
}

func (s *graphServer) Neighbourhood(
	ctx context.Context,
	message *pb.NeighbourhoodRequest,
) (*pb.NeighbourhoodResponse, error) {
	return serve(ctx, message, neighbourhoodRequestFrom, s.service.Neighbourhood, Neighbourhood.proto)
}

func (s *graphServer) History(ctx context.Context, message *pb.HistoryRequest) (*pb.HistoryResponse, error) {
	return serve(ctx, message, historyRequestFrom, s.service.History, HistoryResult.proto)
}

func (s *graphServer) Changes(ctx context.Context, message *pb.ChangesRequest) (*pb.ChangesResponse, error) {
	return serve(ctx, message, changesRequestFrom, s.service.Changes, Changes.proto)
}

func (s *graphServer) Find(ctx context.Context, message *pb.FindRequest) (*pb.FindResponse, error) {
	return serve(ctx, message, findRequestFrom, s.service.Find, Matches.proto)
}

func (s *graphServer) Path(ctx context.Context, message *pb.PathRequest) (*pb.PathResponse, error) {
	return serve(ctx, message, pathRequestFrom, s.service.Path, Path.proto)
}

func (s *graphServer) Diff(ctx context.Context, message *pb.DiffRequest) (*pb.ChangesResponse, error) {
	return serve(ctx, message, diffRequestFrom, s.service.Diff, Changes.proto)
}

func (s *graphServer) Explain(ctx context.Context, message *pb.ExplainRequest) (*pb.ExplainResponse, error) {
	return serve(ctx, message, explainRequestFrom, s.service.Explain, Explanation.proto)
}

func (s *graphServer) Coverage(ctx context.Context, message *pb.CoverageRequest) (*pb.CoverageResponse, error) {
	return serve(ctx, message, coverageRequestFrom, s.service.Coverage, CoverageResult.proto)
}

func (s *graphServer) Catalog(ctx context.Context, message *pb.CatalogRequest) (*pb.CatalogResponse, error) {
	return serve(ctx, message, catalogRequestFrom, s.service.Catalog, CatalogResult.proto)
}

func (s *graphServer) ActionRuns(ctx context.Context, message *pb.ActionRunsRequest) (*pb.ActionRunsResponse, error) {
	return serve(ctx, message, actionRunsRequestFrom, s.service.ActionRuns, ActionRunsResult.proto)
}

// Watch takes the watch and sends its deltas until the watch ends. The headers go out once the service holds the watch,
// which is how the client knows it was taken. A clean end of the service's stream ends the call without an error.
func (s *graphServer) Watch(message *pb.WatchRequest, call pb.HostGraph_WatchServer) error {
	if err := sized(message); err != nil {
		return statusOf(err)
	}
	request, err := watchRequestFrom(message)
	if err != nil {
		return statusOf(requestError(err))
	}
	if err = request.validate(); err != nil {
		return statusOf(err)
	}
	if s.lifetime.Err() != nil {
		return statusOf(ErrUnavailable)
	}
	ctx, cancel := context.WithCancel(call.Context())
	defer cancel()
	stop := context.AfterFunc(s.lifetime, cancel)
	defer stop()
	watch, err := s.service.Watch(ctx, request)
	if err != nil {
		return statusOf(err)
	}
	defer watch.Close()
	if err = call.SendHeader(metadata.Pairs(watchTakenHeader, "1")); err != nil {
		return err
	}
	for {
		delta, recvErr := watch.Recv()
		switch {
		case recvErr == nil:
		case errors.Is(recvErr, io.EOF), s.lifetime.Err() != nil:
			return nil
		default:
			return statusOf(recvErr)
		}
		if err = call.Send(delta.proto()); err != nil {
			return err
		}
	}
}
