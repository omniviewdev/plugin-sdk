package exec

import (
	"context"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils"
	execpb "github.com/omniviewdev/plugin-sdk/proto/v1/exec"
)

// PluginServer adapts a Provider to exec RPCs and validates resource admission.
type PluginServer struct {
	execpb.UnimplementedExecPluginServer

	log  logging.Logger
	Impl Provider
}

// grpcCodeForError maps ExecSessionError codes to gRPC status codes.
// It also preserves context cancellation/deadline and existing gRPC statuses.
func grpcCodeForError(err error) codes.Code {
	// Preserve existing gRPC status codes.
	if s, ok := status.FromError(err); ok && s.Code() != codes.OK {
		return s.Code()
	}
	// Map context errors.
	if errors.Is(err, context.Canceled) {
		return codes.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return codes.DeadlineExceeded
	}
	var sessionErr *ExecSessionError
	if errors.As(err, &sessionErr) {
		switch sessionErr.Code {
		case ErrCodeSessionNotFound:
			return codes.NotFound
		case ErrCodeHandlerNotFound:
			return codes.NotFound
		case ErrCodeSessionClosed:
			return codes.FailedPrecondition
		case ErrCodeTerminalError:
			return codes.Internal
		case ErrCodeSessionExists:
			return codes.AlreadyExists
		}
	}
	return codes.Internal
}

// createSessionError is the status of a failed CreateSession. A failure the provider
// classified (a manager that has been closed refuses a start with CONNECTION_ERROR) keeps its
// classification across the transport, as every failure of CreateResourceSession does; any
// other failure is reported as it always was.
func createSessionError(err error) error {
	var classified *resourcev2.ResourceOperationError
	if errors.As(err, &classified) {
		return resourceplugin.ResourceRPCError(err)
	}
	return status.Errorf(grpcCodeForError(err), "%v", err)
}

// GetSupportedResources encodes supported handler metadata without callbacks.
func (s *PluginServer) GetSupportedResources(
	ctx context.Context,
	_ *emptypb.Empty,
) (*execpb.GetSupportedResourcesResponse, error) {
	resp := s.Impl.GetSupportedResources(types.PluginContextFromContext(ctx))
	handlers := make([]*execpb.ExecHandler, 0, len(resp))
	for i := range resp {
		handlers = append(handlers, resp[i].ToProto())
	}
	return &execpb.GetSupportedResourcesResponse{
		Handlers: handlers,
	}, nil
}

// GetSession returns session metadata or a classified RPC error.
func (s *PluginServer) GetSession(
	ctx context.Context,
	in *execpb.GetSessionRequest,
) (*execpb.GetSessionResponse, error) {
	if in == nil {
		return nil, status.Errorf(codes.InvalidArgument, "request is nil")
	}
	resp, err := s.Impl.GetSession(types.PluginContextFromContext(ctx), in.GetId())
	if err != nil {
		return nil, status.Errorf(grpcCodeForError(err), "%v", err)
	}

	return &execpb.GetSessionResponse{
		Session: resp.ToProto(),
		Success: true,
	}, nil
}

// ListSessions returns snapshots of the provider's current sessions.
func (s *PluginServer) ListSessions(
	ctx context.Context,
	in *emptypb.Empty,
) (*execpb.ListSessionsResponse, error) {
	if in == nil {
		return nil, status.Errorf(codes.InvalidArgument, "request is nil")
	}
	resp, err := s.Impl.ListSessions(types.PluginContextFromContext(ctx))
	if err != nil {
		return nil, status.Errorf(grpcCodeForError(err), "%v", err)
	}

	sessions := make([]*execpb.Session, 0, len(resp))
	for _, session := range resp {
		sessions = append(sessions, session.ToProto())
	}

	return &execpb.ListSessionsResponse{
		Sessions: sessions,
		Success:  true,
	}, nil
}

// CreateSession accepts only ordinary sessions; resource intent requires the versioned RPC.
func (s *PluginServer) CreateSession(
	ctx context.Context,
	in *execpb.SessionOptions,
) (*execpb.CreateSessionResponse, error) {
	if in == nil {
		return nil, status.Errorf(codes.InvalidArgument, "request is nil")
	}
	opts, err := NewSessionOptionsFromProto(in)
	if err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	if opts.HasResourceIntent() {
		return nil, resourceplugin.ResourceRPCError(
			resourcev2.NewError("UNSUPPORTED", "resource sessions require CreateResourceSession"),
		)
	}
	resp, err := s.Impl.CreateSession(
		types.PluginContextFromContext(ctx),
		*opts,
	)
	if err != nil {
		return nil, createSessionError(err)
	}

	return &execpb.CreateSessionResponse{
		Session: resp.ToProto(),
		Success: true,
	}, nil
}

// CreateResourceSession validates wire admission and the returned session binding.
func (s *PluginServer) CreateResourceSession(
	ctx context.Context,
	in *execpb.SessionOptions,
) (*execpb.ResourceSessionResponse, error) {
	ctx, contextErr := resourceplugin.IncomingSessionContext(ctx)
	if contextErr != nil {
		return nil, resourceplugin.ResourceRPCError(contextErr)
	}
	if in == nil || in.GetResourceWireVersion() != contract.ExecSessionWire {
		return nil, resourceplugin.ResourceRPCError(
			resourcev2.NewError("UNSUPPORTED", "resource session wire version must be 2"),
		)
	}
	opts, err := NewSessionOptionsFromProto(in)
	if err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	if validationErr := ValidateResourceSessionOptions(*opts); validationErr != nil {
		return nil, resourceplugin.ResourceRPCError(validationErr)
	}
	provider, ok := s.Impl.(ResourceSessionProvider)
	if !ok {
		return nil, resourceplugin.ResourceRPCError(
			resourcev2.NewError("UNSUPPORTED", "resource exec provider unavailable"),
		)
	}
	pc := types.PluginContextFromContext(ctx)
	if pc == nil {
		pc = &types.PluginContext{Context: ctx}
	}
	session, err := provider.CreateResourceSession(pc, *opts)
	if err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	if err := validateResourceSessionResult(session, opts.ID); err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	response := &execpb.ResourceSessionResponse{
		ResourceWireVersion: contract.ExecSessionWire,
		Session:             session.ToProto(),
	}
	if proto.Size(response) > resourcev2.MaxMessageBytes {
		return nil, resourceplugin.ResourceRPCError(
			resourcev2.NewError("RESOURCE_LIMIT", "Resource exec response exceeds wire limit."),
		)
	}
	return response, nil
}

// PlanNativeCommand validates resource admission and returns a plan, never a session.
func (s *PluginServer) PlanNativeCommand(
	ctx context.Context,
	in *execpb.SessionOptions,
) (*execpb.PlanNativeCommandResponse, error) {
	ctx, err := resourceplugin.IncomingSessionContext(ctx)
	if err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	if in == nil || in.GetResourceWireVersion() != contract.ExecSessionWire {
		return nil, resourceplugin.ResourceRPCError(
			resourcev2.NewError("UNSUPPORTED", "native command resource wire version must be 2"),
		)
	}
	opts, err := NewSessionOptionsFromProto(in)
	if err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	if err := ValidateNativeCommandOptions(*opts); err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	provider, ok := s.Impl.(NativeCommandProvider)
	if !ok {
		return nil, resourceplugin.ResourceRPCError(
			resourcev2.NewError("UNSUPPORTED", "native command provider unavailable"),
		)
	}
	pc := types.PluginContextFromContext(ctx)
	if pc == nil {
		pc = &types.PluginContext{Context: ctx}
	}
	command, err := provider.PlanNativeCommand(pc, *opts)
	if err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	if err := ValidateNativeCommand(command); err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	response := &execpb.PlanNativeCommandResponse{
		ResourceWireVersion: contract.ExecSessionWire,
		Command: &execpb.NativeCommand{
			Executable: command.Executable,
			Args:       command.Args,
			Env:        command.Env,
			Cwd:        command.Cwd,
		},
	}
	if proto.Size(response) > resourcev2.MaxMessageBytes {
		return nil, resourceplugin.ResourceRPCError(
			resourcev2.NewError("RESOURCE_LIMIT", "Native command response exceeds wire limit."),
		)
	}
	return response, nil
}

// AttachSession attaches the session and returns its buffered output.
func (s *PluginServer) AttachSession(
	ctx context.Context,
	in *execpb.AttachSessionRequest,
) (*execpb.AttachSessionResponse, error) {
	if in == nil {
		return nil, status.Errorf(codes.InvalidArgument, "request is nil")
	}
	resp, buffer, err := s.Impl.AttachSession(types.PluginContextFromContext(ctx), in.GetId())
	if err != nil {
		return nil, status.Errorf(grpcCodeForError(err), "%v", err)
	}

	return &execpb.AttachSessionResponse{
		Session: resp.ToProto(),
		Buffer:  buffer,
	}, nil
}

// DetachSession detaches the session without terminating it.
func (s *PluginServer) DetachSession(
	ctx context.Context,
	in *execpb.AttachSessionRequest,
) (*execpb.AttachSessionResponse, error) {
	if in == nil {
		return nil, status.Errorf(codes.InvalidArgument, "request is nil")
	}
	resp, err := s.Impl.DetachSession(types.PluginContextFromContext(ctx), in.GetId())
	if err != nil {
		return nil, status.Errorf(grpcCodeForError(err), "%v", err)
	}

	return &execpb.AttachSessionResponse{
		Session: resp.ToProto(),
	}, nil
}

// CloseSession releases the session and maps provider failures to RPC status.
func (s *PluginServer) CloseSession(
	ctx context.Context,
	in *execpb.CloseSessionRequest,
) (*execpb.CloseSessionResponse, error) {
	if in == nil {
		return nil, status.Errorf(codes.InvalidArgument, "request is nil")
	}
	if err := s.Impl.CloseSession(types.PluginContextFromContext(ctx), in.GetId()); err != nil {
		return nil, status.Errorf(grpcCodeForError(err), "%v", err)
	}
	return &execpb.CloseSessionResponse{
		Success: true,
	}, nil
}

// ResizeSession forwards dimensions to the provider for terminal validation.
func (s *PluginServer) ResizeSession(
	ctx context.Context,
	in *execpb.ResizeSessionRequest,
) (*execpb.ResizeSessionResponse, error) {
	if in == nil {
		return nil, status.Errorf(codes.InvalidArgument, "request is nil")
	}
	if err := s.Impl.ResizeSession(
		types.PluginContextFromContext(ctx),
		in.GetId(),
		in.GetRows(),
		in.GetCols(),
	); err != nil {
		return nil, status.Errorf(grpcCodeForError(err), "%v", err)
	}

	return &execpb.ResizeSessionResponse{
		Success: true,
	}, nil
}

// Stream multiplexes session input and output for the lifetime of the RPC.
func (s *PluginServer) Stream(stream execpb.ExecPlugin_StreamServer) (streamErr error) {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	ctx, obsStream := utils.BeginStream(ctx, s.log, "exec", "exec_stream")
	defer func() { obsStream.Close(ctx, streamErr) }()

	multiplexer := make(chan StreamInput)
	defer close(multiplexer)
	out, err := s.Impl.Stream(ctx, multiplexer)
	if err != nil {
		obsStream.OpenFailed(ctx, err)
		return err
	}
	obsStream.OpenDone()

	// handle the output — pass cancel so send errors break the recv loop
	go s.handleOut(ctx, cancel, out, stream)

	// handle the input
	for {
		var in *execpb.StreamInput
		in, err = stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("failed to receive stream: %w", err)
		}
		msg := NewStreamInputFromProto(in)
		select {
		case multiplexer <- msg:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *PluginServer) handleOut(
	ctx context.Context,
	cancel context.CancelFunc,
	out <-chan StreamOutput,
	stream execpb.ExecPlugin_StreamServer,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-out:
			if !ok {
				return
			}
			if err := stream.Send(msg.ToProto()); err != nil {
				if s.log != nil {
					s.log.Debugw(ctx, "exec stream send failed", "error_code", obs.ErrorCode(err, ""))
				}
				cancel() // unblock the recv loop
				return
			}
		}
	}
}
