package settings

import (
	"context"
	"errors"
	"fmt"
	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/utils"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	"github.com/omniviewdev/plugin-sdk/settings"
)

// SettingsPluginServer exposes a provider through the settings RPC service.
// Cancellation releases the persistence callback waiting for acknowledgement.
type SettingsPluginServer struct {
	// This is the real implementation
	Impl Provider
}

// ListSettings serializes provider metadata into a new response map.
func (s *SettingsPluginServer) ListSettings(
	_ context.Context,
	_ *emptypb.Empty,
) (*settingspb.ListSettingsResponse, error) {
	resp := s.Impl.ListSettings()

	settings := make(map[string]*settingspb.Setting)
	for k := range resp {
		settings[k] = ToProtoSetting(resp[k])
	}

	return &settingspb.ListSettingsResponse{
		Settings: settings,
	}, nil
}

// GetSetting returns metadata or an Internal status when the provider fails.
func (s *SettingsPluginServer) GetSetting(
	_ context.Context,
	in *settingspb.GetSettingRequest,
) (*settingspb.Setting, error) {
	resp, err := s.Impl.GetSetting(in.GetId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get setting: %s", err.Error())
	}

	return ToProtoSetting(resp), nil
}

// GetSettingValue encodes the provider value or reports an Internal status.
func (s *SettingsPluginServer) GetSettingValue(
	_ context.Context,
	in *settingspb.GetSettingValueRequest,
) (*settingspb.GetSettingValueResponse, error) {
	resp, err := s.Impl.GetSettingValue(in.GetId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get setting value: %s", err.Error())
	}

	value, err := ConvertInterfaceToAny(resp)
	if err != nil {
		return nil, status.Errorf(
			codes.Internal,
			"failed to convert setting value: %s",
			err.Error(),
		)
	}

	return &settingspb.GetSettingValueResponse{
		Value: value,
	}, nil
}

// CommitSettings keeps validation, persistence and publication in one provider transaction.
func (s *SettingsPluginServer) CommitSettings(stream settingspb.SettingsPlugin_CommitSettingsServer) (commitErr error) {
	ctx, obsStream := utils.BeginStream(stream.Context(), logging.Default().Named("settings.plugin.server"), "settings", "commit_settings")
	defer func() { obsStream.Close(ctx, commitErr) }()
	request, err := stream.Recv()
	if err != nil {
		obsStream.OpenFailed(ctx, err)
		return err
	}
	if request.GetProposal() == nil {
		obsStream.OpenFailed(ctx, status.Error(codes.InvalidArgument, "settings proposal required"))
		return status.Error(codes.InvalidArgument, "settings proposal required")
	}
	values, err := decodeValues(request.GetProposal())
	if err != nil {
		obsStream.OpenFailed(ctx, err)
		return status.Error(codes.InvalidArgument, "invalid settings proposal")
	}
	obsStream.OpenDone()
	var result settings.CommitResult
	if request.GetProposal().GetOverrides() != nil {
		result, err = s.commitOverrides(stream, request.GetProposal())
	} else {
		result, err = s.Impl.CommitSettings(stream.Context(), values, exchange(stream, encodeValues))
	}
	if err != nil {
		var validationErr *settings.ValidationError
		if errors.As(err, &validationErr) {
			logging.Default().Named("settings.plugin.server").Debugw(ctx, "settings commit rejected",
				"error_code", "validation", "value_count", len(values))
			return status.Errorf(codes.InvalidArgument, "settings commit rejected: %s", err)
		}
		logging.Default().Named("settings.plugin.server").Warnw(ctx, "settings commit failed",
			"error_code", obs.ErrorCode(err, ""), "error_type", fmt.Sprintf("%T", err), "value_count", len(values))
		return status.Errorf(codes.FailedPrecondition, "settings commit rejected: %s", err)
	}
	return stream.Send(&settingspb.CommitSettingsResponse{
		Phase: &settingspb.CommitSettingsResponse_Result{
			Result: &settingspb.CommitSettingsResult{
				Committed: result.Committed,
				Applied:   result.Applied,
				Uncertain: result.Uncertain,
			},
		},
	})
}

// overridesCommitter is what the wire needs of a settings.OverridesProvider.
type overridesCommitter interface {
	CommitOverrides(context.Context, settings.Overrides, func(settings.Overrides) error) (settings.CommitResult, error)
}

// commitOverrides replaces the whole per-connection table, through the same exchange as a plugin-level commit.
func (s *SettingsPluginServer) commitOverrides(
	stream settingspb.SettingsPlugin_CommitSettingsServer, proposal *settingspb.SettingsValues,
) (settings.CommitResult, error) {
	committer, ok := s.Impl.(overridesCommitter)
	if !ok {
		return settings.CommitResult{}, ErrOverridesUnsupported
	}
	table, err := decodeOverrides(proposal)
	if err == nil && len(proposal.GetValues()) != 0 {
		err = errors.New("proposal holds both values and overrides")
	}
	if err != nil {
		return settings.CommitResult{}, &settings.ValidationError{Err: err}
	}
	return committer.CommitOverrides(stream.Context(), table, exchange(stream, encodeOverrides))
}

// exchange sends the normalized changes to the host as the prepared reply and waits for its acknowledgement
// that they are persisted.
func exchange[T any](
	stream settingspb.SettingsPlugin_CommitSettingsServer, encode func(T) (*settingspb.SettingsValues, error),
) func(T) error {
	return func(normalized T) error {
		if contextErr := stream.Context().Err(); contextErr != nil {
			return contextErr
		}
		prepared, encodeErr := encode(normalized)
		if encodeErr != nil {
			return encodeErr
		}
		response := &settingspb.CommitSettingsResponse{
			Phase: &settingspb.CommitSettingsResponse_Prepared{Prepared: prepared},
		}
		if sendErr := stream.Send(response); sendErr != nil {
			return sendErr
		}
		ack, receiveErr := stream.Recv()
		if receiveErr != nil {
			return receiveErr
		}
		if _, ok := ack.GetPhase().(*settingspb.CommitSettingsRequest_Persisted); !ok || !ack.GetPersisted() {
			return status.Error(codes.Aborted, "settings persistence aborted")
		}
		return nil
	}
}

// ValidateSetting executes registered callbacks in the plugin, without mutating values.
func (s *SettingsPluginServer) ValidateSetting(
	_ context.Context,
	in *settingspb.ValidateSettingRequest,
) (*settingspb.ValidateSettingResponse, error) {
	value, err := ConvertAnyToInterface(in.GetValue())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validation input")
	}
	result, err := s.Impl.ValidateSetting(in.GetId(), value)
	if err != nil {
		return nil, status.Error(codes.NotFound, "setting validation unavailable")
	}
	return &settingspb.ValidateSettingResponse{Valid: result.Valid, Code: result.Code, Message: result.Message}, nil
}
