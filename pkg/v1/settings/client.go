// Package settings adapts plugin preferences and validation to the v1 gRPC transport.
package settings

import (
	"context"
	"errors"
	"fmt"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	"github.com/omniviewdev/plugin-sdk/settings"
)

// LegacyCategoryID is the ID of the root page every plugin exposes.
const LegacyCategoryID = "plugin"

// Client forwards settings operations over an existing gRPC connection.
// Callers own the connection; commits honor caller cancellation and a bounded deadline.
type Client struct {
	client settingspb.SettingsPluginClient
}

var _ Provider = (*Client)(nil)
var _ CategoryLister = (*Client)(nil)
var _ OverridesCommitter = (*Client)(nil)

// ErrOverridesUnsupported reports a plugin that cannot hold per-connection values: it answered with Unimplemented,
// or its prepared reply held no table, as an SDK before v0.28.0 sends.
var ErrOverridesUnsupported = errors.New("plugin does not support per-connection settings")

// ListSettings returns remote metadata, or nil when the RPC fails.
func (c *Client) ListSettings() map[string]settings.Setting {
	resp, err := c.client.ListSettings(context.Background(), &emptypb.Empty{})
	if err != nil {
		// the receiver never emits an error, so a failure here is transport-level
		settingsClientLog().Warnw(context.Background(), "settings list failed", "grpc_code", status.Code(err).String())
		return nil
	}

	m := make(map[string]settings.Setting)
	for k, v := range resp.GetSettings() {
		m[k] = FromProtoSetting(v)
	}

	return m
}

// ListCategories returns the remote pages in declared order. A plugin that predates
// the RPC answers Unimplemented; its flat ListSettings map is then wrapped as the
// single root page "plugin".
func (c *Client) ListCategories() ([]settings.Category, error) {
	resp, err := c.client.ListCategories(context.Background(), &emptypb.Empty{})
	if err != nil {
		if status.Code(err) != codes.Unimplemented {
			return nil, err
		}
		return []settings.Category{{ID: LegacyCategoryID, Settings: c.ListSettings()}}, nil
	}
	cats := make([]settings.Category, 0, len(resp.GetCategories()))
	for _, wire := range resp.GetCategories() {
		cat, convErr := FromProtoCategory(wire)
		if convErr != nil {
			return nil, convErr
		}
		cats = append(cats, cat)
	}
	return cats, nil
}

// GetSetting returns remote metadata or the RPC error.
func (c *Client) GetSetting(id string) (settings.Setting, error) {
	resp, err := c.client.GetSetting(context.Background(), &settingspb.GetSettingRequest{Id: id})
	if err != nil {
		return settings.Setting{}, err
	}
	return FromProtoSetting(resp), nil
}

// GetSettingValue decodes a remote value, returning RPC or conversion errors.
func (c *Client) GetSettingValue(id string) (any, error) {
	resp, err := c.client.GetSettingValue(
		context.Background(),
		&settingspb.GetSettingValueRequest{Id: id},
	)
	if err != nil {
		return nil, err
	}
	return ConvertAnyToInterface(resp.GetValue())
}

// CommitSettings persists normalized remote values before acknowledging publication.
// Keys remain opaque plugin setting IDs, matching ListSettings and hydration.
// A lost response after persistence is durable success with uncertain application.
func (c *Client) CommitSettings(
	ctx context.Context,
	values map[string]any,
	persist settings.PersistFunc,
) (settings.CommitResult, error) {
	encoded, err := encodeValues(values)
	if err != nil {
		return settings.CommitResult{}, err
	}
	// The plugin tells its change subscribers nothing for values that are already in effect. A plugin built
	// before the field existed ignores it and tells them once.
	encoded.Baseline = settings.IsBaseline(ctx)
	return commit(ctx, c.client, encoded, decodeValues, persist)
}

// CommitOverrides replaces the plugin's whole per-connection table, persisting like CommitSettings. A plugin that
// cannot hold one is not changed, persist is not called and ErrOverridesUnsupported is returned. A refused table
// is an InvalidArgument status whose BadRequest detail names its offenders: see settings.ConnectionField and
// settings.OverrideField.
func (c *Client) CommitOverrides(
	ctx context.Context, table settings.Overrides, persist settings.OverridesPersistFunc,
) (settings.CommitResult, error) {
	encoded, err := encodeOverrides(table)
	if err != nil {
		return settings.CommitResult{}, err
	}
	var failure error // persist's own error, which is never the plugin's Unimplemented answer
	result, err := commit(ctx, c.client, encoded, decodeOverrides, func(echo settings.Overrides) error {
		if persist != nil {
			failure = persist(echo)
		}
		return failure
	})
	if failure == nil && status.Code(err) == codes.Unimplemented {
		return settings.CommitResult{}, ErrOverridesUnsupported
	}
	return result, err
}

// commit runs the proposal, prepared, acknowledgement and result phases. It decodes the prepared reply and hands it
// to persist, which may be nil; a failure of either aborts the commit before anything is acknowledged.
func commit[T any](
	ctx context.Context, rpc settingspb.SettingsPluginClient, encoded *settingspb.SettingsValues,
	decode func(*settingspb.SettingsValues) (T, error), persist func(T) error,
) (settings.CommitResult, error) {
	const commitTimeout = 30 * time.Second
	ctx, cancel := context.WithTimeout(ctx, commitTimeout)
	defer cancel()
	stream, err := rpc.CommitSettings(ctx)
	if err != nil {
		return settings.CommitResult{}, err
	}
	proposal := &settingspb.CommitSettingsRequest{
		Phase: &settingspb.CommitSettingsRequest_Proposal{Proposal: encoded},
	}
	if err = stream.Send(proposal); err != nil {
		return settings.CommitResult{}, err
	}
	response, err := stream.Recv()
	if err != nil {
		return settings.CommitResult{}, err
	}
	if response.GetPrepared() == nil {
		return settings.CommitResult{}, errors.New("settings commit did not prepare values")
	}
	prepared, err := decode(response.GetPrepared())
	if err == nil && persist != nil {
		err = persist(prepared)
	}
	if err != nil {
		if sendErr := stream.Send(&settingspb.CommitSettingsRequest{
			Phase: &settingspb.CommitSettingsRequest_Persisted{Persisted: false},
		}); sendErr != nil {
			settingsClientLog().Debugw(ctx, "settings persist abort send failed",
				"grpc_code", status.Code(sendErr).String())
		}
		settingsClientLog().Warnw(ctx, "settings persistence failed", "error_type", fmt.Sprintf("%T", err))
		return settings.CommitResult{}, err
	}
	uncertain := settings.CommitResult{Committed: true, Uncertain: true}
	ack := &settingspb.CommitSettingsRequest{
		Phase: &settingspb.CommitSettingsRequest_Persisted{Persisted: true},
	}
	if err = stream.Send(ack); err != nil {
		settingsClientLog().Warnw(ctx, "settings commit outcome uncertain",
			"reason", "ack_send_failed", "grpc_code", status.Code(err).String())
		return uncertain, nil
	}
	response, err = stream.Recv()
	if err != nil || response.GetResult() == nil {
		settingsClientLog().Warnw(ctx, "settings commit outcome uncertain",
			"reason", "result_missing", "grpc_code", status.Code(err).String())
		return uncertain, nil
	}
	result := response.GetResult()
	if !result.GetCommitted() {
		settingsClientLog().Warnw(ctx, "settings commit outcome uncertain", "reason", "not_committed")
		return uncertain, nil
	}
	return settings.CommitResult{
		Committed: true,
		Applied:   result.GetApplied(),
		Uncertain: result.GetUncertain(),
	}, nil
}

// ValidateSetting runs remote validation without mutation and bounds the RPC lifetime.
func (c *Client) ValidateSetting(id string, value any) (settings.ValidationResult, error) {
	val, err := ConvertInterfaceToAny(value)
	if err != nil {
		return settings.ValidationResult{}, err
	}
	const validationTimeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), validationTimeout)
	defer cancel()
	resp, err := c.client.ValidateSetting(ctx, &settingspb.ValidateSettingRequest{Id: id, Value: val})
	if err != nil {
		return settings.ValidationResult{}, err
	}
	return settings.ValidationResult{Valid: resp.Valid, Code: resp.Code, Message: resp.Message}, nil
}

func settingsClientLog() logging.Logger { return logging.Default().Named("settings.plugin.client") }
