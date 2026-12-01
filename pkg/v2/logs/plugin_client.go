package logsv2

import (
	"context"
	"errors"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// PluginClient is the client the host uses: a Provider over a connection to a log plugin.
type PluginClient struct {
	client logsv2pb.LogPluginClient
	log    logging.Logger
}

var _ Provider = (*PluginClient)(nil)

// NewPluginClient returns a client of the log service on a connection.
func NewPluginClient(conn grpc.ClientConnInterface) *PluginClient {
	return &PluginClient{client: logsv2pb.NewLogPluginClient(conn), log: logging.NewNop()}
}

func clientContext(pc *types.PluginContext) context.Context {
	if pc == nil {
		return context.Background()
	}
	ctx := pc.Context
	if ctx == nil {
		ctx = context.Background()
	}
	bound := *pc
	return types.WithPluginContext(ctx, &bound)
}

// wireSize lets a call send and receive what the wire admits, which is more than gRPC's default
// for what it receives.
func wireSize() []grpc.CallOption {
	return []grpc.CallOption{
		grpc.MaxCallSendMsgSize(resourceplugin.MaxWireBytes),
		grpc.MaxCallRecvMsgSize(resourceplugin.MaxWireBytes),
	}
}

// callError restores the classification of an error of a call.
func callError(err error) error {
	if status.Code(err) == codes.Unimplemented {
		return resourceError("UNSUPPORTED", "Logs RPC unavailable.")
	}
	return resourceplugin.ResourceDomainError(err)
}

// GetSupportedResources lists what the plugin can show logs of.
func (c *PluginClient) GetSupportedResources(pc *types.PluginContext) ([]ResourceInfo, error) {
	reply, err := c.client.GetSupportedResources(clientContext(pc), &emptypb.Empty{}, wireSize()...)
	if err != nil {
		return nil, callError(err)
	}
	resources := make([]ResourceInfo, 0, len(reply.GetResources()))
	for _, r := range reply.GetResources() {
		resources = append(resources, resourceInfoFromProto(r))
	}
	if err = resourcev2.ValidateMetadata(resources); err != nil {
		return nil, err
	}
	return resources, nil
}

// CreateSession checks the route, bounds the frame, and validates what the plugin returns.
func (c *PluginClient) CreateSession(pc *types.PluginContext, opts CreateSessionOptions) (*Session, error) {
	if err := opts.validateRoutes(pc); err != nil {
		return nil, err
	}
	request, err := opts.ToProto()
	if err != nil {
		return nil, err
	}
	rpcContext, err := resourceplugin.OutgoingSessionContext(clientContext(pc))
	if err != nil {
		return nil, err
	}
	admission, admissionError := resourceplugin.ResponseAdmission()
	reply, err := c.client.CreateSession(rpcContext, request, append(wireSize(), admission)...)
	if err != nil {
		return nil, callError(err)
	}
	if err = admissionError(); err != nil {
		return nil, err
	}
	session, err := sessionResult(reply.GetSession())
	if err != nil {
		return nil, err
	}
	if opts.SessionID != "" && session.ID != opts.SessionID {
		return nil, resourceError("PROVIDER_ERROR", "Log session correlation does not match the request.")
	}
	return session, nil
}

// sessionResult accepts only a session that carries an ID and a valid time and is bounded.
func sessionResult(p *logsv2pb.Session) (*Session, error) {
	if p == nil {
		return nil, resourceError("PROVIDER_ERROR", "Logs response requires a session.")
	}
	if p.GetCreatedAt() == nil || p.GetCreatedAt().CheckValid() != nil {
		return nil, resourceError("PROVIDER_ERROR", "Invalid logs session timestamp.")
	}
	if p.GetOptions().GetSinceTime() != nil && p.GetOptions().GetSinceTime().CheckValid() != nil {
		return nil, resourceError("PROVIDER_ERROR", "Invalid logs session timestamp.")
	}
	session := sessionFromProto(p)
	if err := validateSessionResult(session); err != nil {
		return nil, err
	}
	return session, nil
}

// UpdateSelection replaces the selection of a session, and its limit unless it is zero.
func (c *PluginClient) UpdateSelection(
	pc *types.PluginContext, sessionID string, selection SourceSelection, limit int32,
) (SelectionResult, error) {
	reply, err := c.client.UpdateSelection(clientContext(pc), &logsv2pb.UpdateSelectionRequest{
		SessionId: sessionID, Selection: selectionToProto(selection), Limit: limit,
	}, wireSize()...)
	if err != nil {
		return SelectionResult{}, callError(err)
	}
	return SelectionResult{Revision: reply.GetRevision(), Limit: reply.GetLimit()}, nil
}

// ListSources pages the catalog of a session.
func (c *PluginClient) ListSources(pc *types.PluginContext, sessionID string, req ListSourcesRequest) (*SourcePage, error) {
	reply, err := c.client.ListSources(clientContext(pc), listSourcesRequestToProto(sessionID, req), wireSize()...)
	if err != nil {
		return nil, callError(err)
	}
	page := sourcePageFromProto(reply)
	if err = resourcev2.ValidateMetadata(page); err != nil {
		return nil, err
	}
	return page, nil
}

// ListFacetValues pages the values of one dimension of the catalog of a session.
func (c *PluginClient) ListFacetValues(
	pc *types.PluginContext, sessionID string, req FacetValuesRequest,
) (*FacetValuePage, error) {
	reply, err := c.client.ListFacetValues(clientContext(pc), facetValuesRequestToProto(sessionID, req), wireSize()...)
	if err != nil {
		return nil, callError(err)
	}
	page := facetValuesFromProto(reply)
	if err = resourcev2.ValidateMetadata(page); err != nil {
		return nil, err
	}
	return page, nil
}

// GetSession returns a snapshot of a session.
func (c *PluginClient) GetSession(pc *types.PluginContext, sessionID string) (*Session, error) {
	reply, err := c.client.GetSession(clientContext(pc), &logsv2pb.SessionByIdRequest{SessionId: sessionID}, wireSize()...)
	if err != nil {
		return nil, callError(err)
	}
	return sessionResult(reply.GetSession())
}

// ListSessions returns snapshots of the sessions of the plugin.
func (c *PluginClient) ListSessions(pc *types.PluginContext) ([]*Session, error) {
	reply, err := c.client.ListSessions(clientContext(pc), &emptypb.Empty{}, wireSize()...)
	if err != nil {
		return nil, callError(err)
	}
	sessions := make([]*Session, 0, len(reply.GetSessions()))
	for _, p := range reply.GetSessions() {
		session, err := sessionResult(p)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, nil
}

// CloseSession ends a session.
func (c *PluginClient) CloseSession(pc *types.PluginContext, sessionID string) error {
	_, err := c.client.CloseSession(clientContext(pc), &logsv2pb.SessionByIdRequest{SessionId: sessionID}, wireSize()...)
	return callError(err)
}

// Stream carries the traffic of every session. Closing the input closes the sessions, as does
// the end of ctx. When the stream breaks while ctx is alive, the last message of the output is
// one whose Err says why; the output closes after it. The receiver of the output owns it.
func (c *PluginClient) Stream(ctx context.Context, in <-chan StreamInput) (<-chan StreamOutput, error) {
	stream, err := c.client.Stream(ctx, wireSize()...)
	if err != nil {
		return nil, callError(err)
	}
	out := make(chan StreamOutput)
	go c.sendInput(ctx, stream, in)
	go c.receiveOutput(ctx, stream, out)
	return out, nil
}

func (c *PluginClient) sendInput(ctx context.Context, stream logsv2pb.LogPlugin_StreamClient, in <-chan StreamInput) {
	defer func() {
		if err := stream.CloseSend(); err != nil && ctx.Err() == nil {
			c.log.Warnw(ctx, "failed to close the send side of the log stream", "error", err)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case input, ok := <-in:
			if !ok {
				return
			}
			if err := stream.Send(streamInputToProto(input)); err != nil {
				return
			}
		}
	}
}

func (c *PluginClient) receiveOutput(ctx context.Context, stream logsv2pb.LogPlugin_StreamClient, out chan<- StreamOutput) {
	defer close(out)
	for {
		message, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return
			}
			select {
			case out <- StreamOutput{Err: callError(err)}:
			case <-ctx.Done():
			}
			return
		}
		select {
		case out <- streamOutputFromProto(message):
		case <-ctx.Done():
			return
		}
	}
}
