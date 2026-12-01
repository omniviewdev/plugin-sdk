package logsv2

import (
	"context"
	"errors"
	"io"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// PluginServer adapts a log provider to gRPC and keeps the classification of its errors.
type PluginServer struct {
	log  logging.Logger
	Impl Provider
}

var _ logsv2pb.LogPluginServer = (*PluginServer)(nil)

// rpcPluginContext binds native calls to the lifetime of the RPC, including callers that do not
// send serialized plugin metadata.
func rpcPluginContext(ctx context.Context) *types.PluginContext {
	pc := types.PluginContextFromContext(ctx)
	if pc == nil {
		return &types.PluginContext{Context: ctx}
	}
	bound := *pc
	bound.Context = ctx
	return &bound
}

// rpcError maps an error of the provider to its status: the classification crosses, the text
// of the error does not.
func rpcError(err error) error { return resourceplugin.ResourceRPCError(err) }

// bounded returns a reply that fits the wire, and the status of a refusal of one that does not.
func bounded[M proto.Message](reply M) (M, error) {
	if proto.Size(reply) > resourcev2.MaxMessageBytes {
		var none M
		return none, rpcError(resourceError("RESOURCE_LIMIT", "Logs response exceeds wire limit."))
	}
	return reply, nil
}

// GetSupportedResources lists what the provider can show logs of.
func (s *PluginServer) GetSupportedResources(
	ctx context.Context, _ *emptypb.Empty,
) (*logsv2pb.GetSupportedResourcesResponse, error) {
	resources, err := s.Impl.GetSupportedResources(rpcPluginContext(ctx))
	if err != nil {
		return nil, rpcError(err)
	}
	reply := &logsv2pb.GetSupportedResourcesResponse{}
	for _, r := range resources {
		reply.Resources = append(reply.Resources, resourceInfoToProto(r))
	}
	return bounded(reply)
}

// CreateSession admits the wire of the request, checks the trusted route, and returns a session
// only when its snapshot is valid and fits the wire; otherwise it closes the session.
func (s *PluginServer) CreateSession(
	ctx context.Context, in *logsv2pb.CreateSessionRequest,
) (*logsv2pb.CreateSessionResponse, error) {
	ctx, err := resourceplugin.IncomingSessionContext(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	opts, err := CreateSessionOptionsFromProto(in)
	if err != nil {
		return nil, rpcError(err)
	}
	pctx := rpcPluginContext(ctx)
	if err = opts.validateRoutes(pctx); err != nil {
		return nil, rpcError(err)
	}
	session, err := s.Impl.CreateSession(pctx, opts)
	if err != nil {
		return nil, rpcError(err)
	}
	reply, err := s.sessionReply(pctx, session)
	if err != nil {
		return nil, rpcError(err)
	}
	return reply, nil
}

// sessionReply accepts only a valid session that fits the wire, and closes any session whose
// acceptance cannot be returned to the caller.
func (s *PluginServer) sessionReply(pctx *types.PluginContext, session *Session) (*logsv2pb.CreateSessionResponse, error) {
	resultErr := validateSessionResult(session)
	if resultErr == nil {
		reply := &logsv2pb.CreateSessionResponse{Session: sessionToProto(session)}
		if proto.Size(reply) <= resourcev2.MaxMessageBytes {
			return reply, nil
		}
		resultErr = resourceError("RESOURCE_LIMIT", "Logs response exceeds wire limit.")
	}
	if session != nil && session.ID != "" {
		if closeErr := s.Impl.CloseSession(pctx, session.ID); closeErr != nil {
			if s.log != nil {
				s.log.Errorw(pctx.Context, "rejected log session cleanup failed", "error", closeErr)
			}
			return nil, resourceError("INTERNAL", "Log session cleanup failed.")
		}
	}
	return nil, resultErr
}

// UpdateSelection applies a selection and a limit to a session.
func (s *PluginServer) UpdateSelection(
	ctx context.Context, in *logsv2pb.UpdateSelectionRequest,
) (*logsv2pb.UpdateSelectionResponse, error) {
	if in == nil {
		return nil, rpcError(resourceError("INVALID_REQUEST", "Request must not be nil."))
	}
	result, err := s.Impl.UpdateSelection(rpcPluginContext(ctx), in.GetSessionId(), selectionFromProto(in.GetSelection()), in.GetLimit())
	if err != nil {
		return nil, rpcError(err)
	}
	return &logsv2pb.UpdateSelectionResponse{Revision: result.Revision, Limit: result.Limit}, nil
}

// ListSources pages the catalog of a session.
func (s *PluginServer) ListSources(
	ctx context.Context, in *logsv2pb.ListSourcesRequest,
) (*logsv2pb.ListSourcesResponse, error) {
	if in == nil {
		return nil, rpcError(resourceError("INVALID_REQUEST", "Request must not be nil."))
	}
	page, err := s.Impl.ListSources(rpcPluginContext(ctx), in.GetSessionId(), listSourcesRequestFromProto(in))
	if err != nil {
		return nil, rpcError(err)
	}
	return bounded(sourcePageToProto(page))
}

// ListFacetValues pages the values of one dimension.
func (s *PluginServer) ListFacetValues(
	ctx context.Context, in *logsv2pb.ListFacetValuesRequest,
) (*logsv2pb.ListFacetValuesResponse, error) {
	if in == nil {
		return nil, rpcError(resourceError("INVALID_REQUEST", "Request must not be nil."))
	}
	page, err := s.Impl.ListFacetValues(rpcPluginContext(ctx), in.GetSessionId(), facetValuesRequestFromProto(in))
	if err != nil {
		return nil, rpcError(err)
	}
	return bounded(facetValuesToProto(page))
}

// GetSession returns a snapshot of a session.
func (s *PluginServer) GetSession(
	ctx context.Context, in *logsv2pb.SessionByIdRequest,
) (*logsv2pb.GetSessionResponse, error) {
	if in == nil {
		return nil, rpcError(resourceError("INVALID_REQUEST", "Request must not be nil."))
	}
	session, err := s.Impl.GetSession(rpcPluginContext(ctx), in.GetSessionId())
	if err != nil {
		return nil, rpcError(err)
	}
	if err = validateSessionResult(session); err != nil {
		return nil, rpcError(err)
	}
	return bounded(&logsv2pb.GetSessionResponse{Session: sessionToProto(session)})
}

// ListSessions returns snapshots of the sessions of the provider.
func (s *PluginServer) ListSessions(ctx context.Context, _ *emptypb.Empty) (*logsv2pb.ListSessionsResponse, error) {
	sessions, err := s.Impl.ListSessions(rpcPluginContext(ctx))
	if err != nil {
		return nil, rpcError(err)
	}
	reply := &logsv2pb.ListSessionsResponse{}
	for _, session := range sessions {
		if err = validateSessionResult(session); err != nil {
			return nil, rpcError(err)
		}
		reply.Sessions = append(reply.Sessions, sessionToProto(session))
	}
	return bounded(reply)
}

// CloseSession ends a session.
func (s *PluginServer) CloseSession(
	ctx context.Context, in *logsv2pb.SessionByIdRequest,
) (*logsv2pb.CloseSessionResponse, error) {
	if in == nil {
		return nil, rpcError(resourceError("INVALID_REQUEST", "Request must not be nil."))
	}
	if err := s.Impl.CloseSession(rpcPluginContext(ctx), in.GetSessionId()); err != nil {
		return nil, rpcError(err)
	}
	return &logsv2pb.CloseSessionResponse{}, nil
}

// Stream carries the traffic of every session until the RPC ends. The end of the host's side
// of the stream closes the sessions; so does the end of the RPC.
func (s *PluginServer) Stream(stream logsv2pb.LogPlugin_StreamServer) (streamErr error) {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	ctx, obsStream := utils.BeginStream(ctx, s.log, "logs", "log_stream")
	defer func() { obsStream.Close(ctx, streamErr) }()

	input := make(chan StreamInput)
	out, err := s.Impl.Stream(ctx, input)
	if err != nil {
		obsStream.OpenFailed(ctx, err)
		return rpcError(err)
	}
	obsStream.OpenDone()

	go s.sendOutput(ctx, cancel, out, stream)

	for {
		in, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				close(input)
				return nil
			}
			return err
		}
		select {
		case input <- streamInputFromProto(in):
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		}
	}
}

// sendOutput writes the output of the provider to the stream. A write that fails ends the
// RPC, so that its readers and the sessions are released.
func (s *PluginServer) sendOutput(
	ctx context.Context, cancel context.CancelFunc, out <-chan StreamOutput, stream logsv2pb.LogPlugin_StreamServer,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case output, ok := <-out:
			if !ok {
				return
			}
			message := streamOutputToProto(&output)
			if err := stream.Send(message); err != nil {
				if s.log != nil && status.Code(err) != codes.Canceled {
					s.log.Warnw(ctx, "failed to send log stream output", "session_id", output.SessionID, "error", err)
				}
				cancel()
				return
			}
		}
	}
}
