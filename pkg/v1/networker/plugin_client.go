package networker

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/emptypb"

	logging "github.com/omniviewdev/plugin-sdk/log"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	networkerpb "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
)

// PluginClient manages remote forwarding sessions through resource-aware gRPC calls.
type PluginClient struct {
	client networkerpb.NetworkerPluginClient
	log    logging.Logger
}

var _ Provider = (*PluginClient)(nil)

// rpcContext extracts the caller's context for gRPC and returns a shallow copy
// of the PluginContext with its Context field cleared (to avoid redundant storage).
// This preserves the caller's cancellation/deadline on the gRPC call.
func rpcContext(ctx *types.PluginContext) (context.Context, *types.PluginContext) {
	if ctx == nil {
		return resourceplugin.AnnounceFeatureExtensions(context.Background()), &types.PluginContext{}
	}
	grpcCtx := ctx.Context
	if grpcCtx == nil {
		grpcCtx = context.Background()
	}
	cp := *ctx
	cp.Context = nil
	return resourceplugin.AnnounceFeatureExtensions(grpcCtx), &cp
}

// GetSupportedPortForwardTargets returns the list of targets that are supported
// by this plugin for port forwarding.
func (p *PluginClient) GetSupportedPortForwardTargets(ctx *types.PluginContext) ([]string, error) {
	grpcCtx, pctx := rpcContext(ctx)
	resp, err := p.client.GetSupportedPortForwardTargets(
		types.WithPluginContext(grpcCtx, pctx),
		&emptypb.Empty{},
	)
	if err != nil {
		// An older plugin sends the text of its error.
		return nil, networkRPCError(err)
	}

	return resp.GetResources(), nil
}

// GetPortForwardSession returns a port forward session by ID.
func (p *PluginClient) GetPortForwardSession(
	ctx *types.PluginContext,
	sessionID string,
) (*PortForwardSession, error) {
	grpcCtx, pctx := rpcContext(ctx)
	options, admissionError := networkResponseOptions()
	resp, err := p.client.GetPortForwardSession(
		types.WithPluginContext(grpcCtx, pctx),
		&networkerpb.PortForwardSessionByIdRequest{Id: sessionID},
		options...,
	)
	if err != nil {
		return nil, resourceplugin.ResourceDomainError(err)
	}
	if err := admissionError(); err != nil {
		return nil, err
	}
	if resp.GetSession() == nil {
		return nil, fmt.Errorf("server returned nil session for %q", sessionID)
	}

	return NewPortForwardSessionFromProto(resp.GetSession())
}

// ListPortForwardSessions returns all of the port forward sessions.
func (p *PluginClient) ListPortForwardSessions(
	ctx *types.PluginContext,
) ([]*PortForwardSession, error) {
	grpcCtx, pctx := rpcContext(ctx)
	options, admissionError := networkResponseOptions()
	resp, err := p.client.ListPortForwardSessions(
		types.WithPluginContext(grpcCtx, pctx),
		&emptypb.Empty{},
		options...,
	)
	if err != nil {
		return nil, resourceplugin.ResourceDomainError(err)
	}
	if err := admissionError(); err != nil {
		return nil, err
	}

	found := resp.GetSessions()

	sessions := make([]*PortForwardSession, 0, len(found))
	for _, s := range found {
		session, err := NewPortForwardSessionFromProto(s)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, nil
}

// FindPortForwardSessions returns all of the port forward sessions that match the given request.
func (p *PluginClient) FindPortForwardSessions(
	ctx *types.PluginContext,
	req FindPortForwardSessionRequest,
) ([]*PortForwardSession, error) {
	grpcCtx, pctx := rpcContext(ctx)
	options, admissionError := networkResponseOptions()
	resp, err := p.client.FindPortForwardSessions(
		types.WithPluginContext(grpcCtx, pctx),
		req.ToProto(),
		options...,
	)
	if err != nil {
		return nil, resourceplugin.ResourceDomainError(err)
	}
	if err := admissionError(); err != nil {
		return nil, err
	}

	found := resp.GetSessions()
	sessions := make([]*PortForwardSession, 0, len(found))
	for _, s := range found {
		session, err := NewPortForwardSessionFromProto(s)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, nil
}

// StartPortForwardSession starts a static forward or dispatches resource options
// through the lossless resource RPC without falling back to the legacy RPC.
func (p *PluginClient) StartPortForwardSession(
	ctx *types.PluginContext,
	opts PortForwardSessionOptions,
) (*PortForwardSession, error) {
	if _, ok := resourceConnection(opts.Connection); ok || opts.ConnectionType == PortForwardConnectionTypeResource {
		return p.StartResourcePortForwardSession(ctx, opts)
	}
	wire, err := opts.ToProto()
	if err != nil {
		return nil, err
	}
	grpcCtx, pctx := rpcContext(ctx)
	options, admissionError := networkResponseOptions()
	resp, err := p.client.StartPortForwardSession(
		types.WithPluginContext(grpcCtx, pctx),
		wire,
		options...,
	)
	if err != nil {
		return nil, refusedStart(err, resourceplugin.ResourceDomainError(err))
	}
	if err := admissionError(); err != nil {
		return nil, err
	}
	if resp.GetSession() == nil {
		return nil, fmt.Errorf("server returned nil session after start")
	}

	return NewPortForwardSessionFromProto(resp.GetSession())
}

// ClosePortForwardSession closes the remote session and returns its final snapshot.
func (p *PluginClient) ClosePortForwardSession(
	ctx *types.PluginContext,
	sessionID string,
) (*PortForwardSession, error) {
	grpcCtx, pctx := rpcContext(ctx)
	options, admissionError := networkResponseOptions()
	resp, err := p.client.ClosePortForwardSession(
		types.WithPluginContext(grpcCtx, pctx),
		&networkerpb.PortForwardSessionByIdRequest{Id: sessionID},
		options...,
	)
	if err != nil {
		return nil, resourceplugin.ResourceDomainError(err)
	}
	if err := admissionError(); err != nil {
		return nil, err
	}
	if resp.GetSession() == nil {
		return nil, fmt.Errorf("server returned nil session after close for %q", sessionID)
	}

	return NewPortForwardSessionFromProto(resp.GetSession())
}

const remoteShutdownTimeout = 30 * time.Second

// StopAll performs a best-effort shutdown of all remote sessions by listing
// them and closing each individually. Per-session close errors are logged
// but do not stop the loop.
func (p *PluginClient) StopAll() {
	log := p.log
	if log == nil {
		log = logging.NewNop()
	}

	ctx, cancel := context.WithTimeout(context.Background(), remoteShutdownTimeout)
	defer cancel()

	// Wrap with an empty PluginContext so gRPC interceptors see consistent metadata.
	ctx = types.WithPluginContext(ctx, &types.PluginContext{})

	options, admissionError := networkResponseOptions()
	resp, err := p.client.ListPortForwardSessions(ctx, &emptypb.Empty{}, options...)
	if err == nil {
		err = admissionError()
	}
	if err != nil {
		log.Warnw(ctx, "StopAll: failed to list sessions", "error_class", errorClass(err))
		return
	}

	for _, s := range resp.GetSessions() {
		if s.GetId() == "" {
			continue
		}
		options, admissionError := networkResponseOptions()
		if _, closeErr := p.client.ClosePortForwardSession(ctx,
			&networkerpb.PortForwardSessionByIdRequest{Id: s.GetId()},
			options...,
		); closeErr != nil {
			log.Warnw(ctx, "StopAll: failed to close session", "session_id", s.GetId(), "error_class", errorClass(closeErr))
		} else if err := admissionError(); err != nil {
			log.Warnw(ctx, "StopAll: failed to admit closed session", "session_id", s.GetId(), "error_class", errorClass(err))
		}
	}
}

// StartResourcePortForwardSession requires resource-v2 support and carries the
// caller's admission observations and cancellation through native readiness.
// An accepted session remains open after this RPC completes.
func (p *PluginClient) StartResourcePortForwardSession(
	ctx *types.PluginContext,
	opts PortForwardSessionOptions,
) (*PortForwardSession, error) {
	if err := validateResourceContext(ctx, opts); err != nil {
		return nil, err
	}
	wire, err := opts.ToProto()
	if err != nil {
		return nil, err
	}
	grpcCtx, pctx := rpcContext(ctx)
	grpcCtx, err = resourceplugin.OutgoingSessionContext(grpcCtx)
	if err != nil {
		return nil, err
	}
	options, admissionError := networkResponseOptions()
	response, err := p.client.StartResourcePortForwardSession(types.WithPluginContext(grpcCtx, pctx), wire, options...)
	if err != nil {
		decoded := resourceplugin.ResourceDomainError(err)
		if status.Code(err) == codes.Unimplemented && resourcev2.ErrorCode(decoded) == "INTERNAL" {
			return nil, resourceUnsupported()
		}
		return nil, refusedStart(err, decoded)
	}
	if err := admissionError(); err != nil {
		return nil, err
	}
	if response.GetResourceWireVersion() != contract.NetworkerSessionWire {
		return nil, resourcev2.NewError("UNSUPPORTED", "Resource wire version 2 is required.")
	}
	if response.GetSession() == nil || response.GetSession().GetResourceConnection() == nil {
		return nil, resourceInvalidResponse()
	}
	return NewPortForwardSessionFromProto(response.GetSession())
}

func networkResponseOptions() ([]grpc.CallOption, func() error) {
	admission, admissionError := resourceplugin.ResponseAdmission()
	return []grpc.CallOption{
		grpc.MaxCallSendMsgSize(resourceplugin.MaxWireBytes),
		grpc.MaxCallRecvMsgSize(resourceplugin.MaxWireBytes),
		admission,
	}, admissionError
}
