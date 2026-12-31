package plugin

import (
	"context"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// saidStatus is status with what it may say beside its state: what it waits for, a code of the set and only while it
// is PENDING, and the ID of its client, which has the form of an operation ID. Both sides ask it, because either may
// be built on another release.
func saidStatus(status types.ConnectionStatus) types.ConnectionStatus {
	if status.Status != types.ConnectionStatusPending || !status.WaitsFor.Known() {
		status.WaitsFor = ""
	}
	status.Found = "" // Only encodeFound sends one.
	if status.ClientID != "" && resourcev2.ValidateOperationID(status.ClientID) != nil {
		status.ClientID = ""
	}
	if status.PlaceState != types.PlaceReached || !types.ValidPlace(status.Place) {
		status.Place = ""
		if status.PlaceState != "" { // A word of a later release, or a place that is none: not known.
			status.PlaceState = types.PlaceNotKnown
		}
	}
	return status
}

// statusForHost is a connection result for the caller of ctx: a status says what it waits for, and the ID of its
// client, only to one that reads it.
func statusForHost(ctx context.Context, value any) any {
	status, ok := value.(types.ConnectionStatus)
	if !ok {
		return value
	}
	if !announcesFeature(ctx, resourcev2.FeatureConnectionWait) {
		status.WaitsFor = ""
	}
	if !announcesFeature(ctx, resourcev2.FeatureConnectionClientID) {
		status.ClientID = ""
	}
	if !announcesFeature(ctx, resourcev2.FeatureWrites) {
		status.Place, status.PlaceState = "", ""
	}
	return saidStatus(status)
}
