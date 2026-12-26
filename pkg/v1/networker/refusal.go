package networker

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
)

// refusalDomain marks the detail of a refused start that carries its reason. A reader that
// does not know the domain skips the detail.
const refusalDomain = "omniview.sdk.networker.v1"

// startRPCError is refused, the status of a start that ended with err, with the reason that
// err states, for a caller that announced that it reads one.
func startRPCError(ctx context.Context, err, refused error) error {
	var end *EndError
	if !errors.As(err, &end) || !resourceplugin.Announced(ctx, resourcev2.FeatureStartRefusal) {
		return refused
	}
	if _, known := reasons[end.Reason]; !known || end.Reason == ReasonUnspecified {
		return refused
	}
	with, detailErr := status.Convert(refused).WithDetails(
		&errdetails.ErrorInfo{Domain: refusalDomain, Reason: string(end.Reason)})
	if detailErr != nil {
		return refused
	}
	return with.Err()
}

// refusedStart is decoded, what a client makes of the status err of a start, as an EndError
// if the plugin said why. The first reason decides, and one that is not known says nothing.
func refusedStart(err, decoded error) error {
	for _, detail := range status.Convert(err).Details() {
		info, ok := detail.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != refusalDomain {
			continue
		}
		reason := Reason(info.GetReason())
		if _, known := reasons[reason]; !known || reason == ReasonUnspecified {
			return decoded
		}
		return &EndError{Reason: reason, Err: decoded}
	}
	return decoded
}
