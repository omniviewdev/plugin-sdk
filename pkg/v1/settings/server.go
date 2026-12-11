package settings

import (
	"context"
	"errors"
	"fmt"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	"github.com/omniviewdev/plugin-sdk/internal/settingswire"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/utils"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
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
	ctx context.Context,
	_ *emptypb.Empty,
) (*settingspb.ListSettingsResponse, error) {
	resp := s.Impl.ListSettings()

	settings := make(map[string]*settingspb.Setting)
	allowNative := nativeManagedAnnounced(ctx)
	for id, setting := range resp {
		if allowNative || !setting.NativeManaged {
			settings[id] = ToProtoSetting(setting)
		}
	}

	return &settingspb.ListSettingsResponse{
		Settings: settings,
	}, nil
}

// GetSetting returns metadata for a setting the caller can see.
func (s *SettingsPluginServer) GetSetting(
	ctx context.Context,
	in *settingspb.GetSettingRequest,
) (*settingspb.Setting, error) {
	resp, err := s.visibleSetting(in.GetId(), nativeManagedAnnounced(ctx))
	if err != nil {
		return nil, settingReadError("setting", err)
	}

	return ToProtoSetting(resp), nil
}

func (s *SettingsPluginServer) visibleSetting(id string, allowNative bool) (settings.Setting, error) {
	setting, err := s.Impl.GetSetting(id)
	if err == nil && setting.NativeManaged && !allowNative {
		return settings.Setting{}, settings.ErrSettingNotFound
	}
	return setting, err
}

func settingReadError(subject string, err error) error {
	if errors.Is(err, settings.ErrSettingNotFound) {
		return status.Error(codes.NotFound, settings.ErrSettingNotFound.Error())
	}
	return status.Errorf(codes.Internal, "failed to get %s: %s", subject, err)
}

// GetSettingValue encodes the value of a setting the caller can see.
func (s *SettingsPluginServer) GetSettingValue(
	ctx context.Context,
	in *settingspb.GetSettingValueRequest,
) (*settingspb.GetSettingValueResponse, error) {
	resp, err := s.settingValue(in.GetId(), nativeManagedAnnounced(ctx))
	if err != nil {
		return nil, settingReadError("setting value", err)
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

func (s *SettingsPluginServer) settingValue(id string, allowNative bool) (any, error) {
	if !allowNative {
		setting, err := s.visibleSetting(id, false)
		if err != nil {
			return nil, err
		}
		// The SDK wrapper carries the value and its access flag in one snapshot.
		if _, wrapped := s.Impl.(*provider); wrapped {
			return setting.Value, nil
		}
	}
	return s.Impl.GetSettingValue(id)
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
	proposal := request.GetProposal()
	if proposal == nil {
		obsStream.OpenFailed(ctx, status.Error(codes.InvalidArgument, "settings proposal required"))
		return status.Error(codes.InvalidArgument, "settings proposal required")
	}
	commitCtx := stream.Context()
	if !nativeManagedAnnounced(commitCtx) {
		commitCtx = settingswire.WithLegacy(commitCtx)
		for id := range proposal.GetValues() {
			if _, err := s.visibleSetting(id, false); errors.Is(err, settings.ErrSettingNotFound) {
				obsStream.OpenFailed(ctx, err)
				return rejection(err, &settings.ValidationError{Err: err})
			}
		}
	}
	table := proposal.GetOverrides()
	var values map[string]any
	if table == nil {
		values, err = decodeValues(proposal)
		if err != nil {
			obsStream.OpenFailed(ctx, err)
			return status.Error(codes.InvalidArgument, "invalid settings proposal")
		}
	}
	obsStream.OpenDone()
	countKey, count := "value_count", len(values)
	var result settings.CommitResult
	if table != nil {
		countKey, count = "connection_count", len(table.GetConnections())
		result, err = s.commitOverrides(commitCtx, stream, proposal)
	} else {
		if proposal.GetBaseline() {
			commitCtx = settings.WithBaseline(commitCtx)
		}
		result, err = s.Impl.CommitSettings(commitCtx, values, exchange(stream, encodeValues))
	}
	if err != nil {
		if errors.Is(err, ErrOverridesUnsupported) {
			return status.Error(codes.Unimplemented, err.Error())
		}
		var validationErr *settings.ValidationError
		if errors.As(err, &validationErr) {
			logging.Default().Named("settings.plugin.server").Debugw(ctx, "settings commit rejected",
				"error_code", "validation", countKey, count)
			return rejection(err, validationErr)
		}
		logging.Default().Named("settings.plugin.server").Warnw(ctx, "settings commit failed",
			"error_code", obs.ErrorCode(err, ""), "error_type", fmt.Sprintf("%T", err), countKey, count)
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

// rejection is the InvalidArgument status of a refused commit. A refused table also names its offenders, as the
// field violations of a BadRequest detail.
func rejection(err error, invalid *settings.ValidationError) error {
	st := status.New(codes.InvalidArgument, "settings commit rejected: "+err.Error())
	if len(invalid.Violations) == 0 {
		return st.Err()
	}
	bad := &errdetails.BadRequest{}
	for _, v := range invalid.Violations {
		bad.FieldViolations = append(bad.FieldViolations,
			&errdetails.BadRequest_FieldViolation{Field: v.Field, Description: v.Description})
	}
	if detailed, detailErr := st.WithDetails(bad); detailErr == nil {
		st = detailed
	}
	return st.Err()
}

// OverridesCommitter is the commit half of settings.OverridesProvider: what the wire needs of a provider that
// holds a per-connection table. The provider NewProviderWrapper returns implements it when its base does.
type OverridesCommitter interface {
	CommitOverrides(context.Context, settings.Overrides, settings.OverridesPersistFunc) (settings.CommitResult, error)
}

// commitOverrides replaces the whole per-connection table, through the same exchange as a plugin-level commit.
func (s *SettingsPluginServer) commitOverrides(
	ctx context.Context, stream settingspb.SettingsPlugin_CommitSettingsServer, proposal *settingspb.SettingsValues,
) (settings.CommitResult, error) {
	committer, ok := s.Impl.(OverridesCommitter)
	if !ok {
		return settings.CommitResult{}, ErrOverridesUnsupported
	}
	if len(proposal.GetValues()) != 0 {
		return settings.CommitResult{}, &settings.ValidationError{Err: errors.New("proposal holds both values and overrides")}
	}
	if settingswire.IsLegacy(ctx) {
		// An old host only sends fields in its visible schema. An ordinary-only
		// proposal can still discard native rows stored by the host, even before
		// this plugin process has loaded any overrides.
		for _, setting := range s.Impl.ListSettings() {
			if setting.NativeManaged {
				return settings.CommitResult{}, settingswire.ErrNativeOverrides
			}
		}
	}
	table, err := decodeOverrides(proposal)
	if err != nil {
		return settings.CommitResult{}, &settings.ValidationError{Err: err}
	}
	return committer.CommitOverrides(ctx, table, exchange(stream, encodeOverrides))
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
	ctx context.Context,
	in *settingspb.ValidateSettingRequest,
) (*settingspb.ValidateSettingResponse, error) {
	id := in.GetId()
	var checked settings.Setting
	allowNative := nativeManagedAnnounced(ctx)
	if !allowNative {
		var err error
		checked, err = s.visibleSetting(id, false)
		if err != nil {
			return nil, status.Error(codes.NotFound, "setting validation unavailable")
		}
	}
	value, err := ConvertAnyToInterface(in.GetValue())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid validation input")
	}
	var result settings.ValidationResult
	if _, wrapped := s.Impl.(*provider); wrapped && !allowNative {
		result = checked.Validation(value)
	} else {
		result, err = s.Impl.ValidateSetting(id, value)
	}
	if err != nil {
		return nil, status.Error(codes.NotFound, "setting validation unavailable")
	}
	return &settingspb.ValidateSettingResponse{Valid: result.Valid, Code: result.Code, Message: result.Message}, nil
}
