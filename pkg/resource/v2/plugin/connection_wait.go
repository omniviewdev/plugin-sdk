package plugin

import (
	"context"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// saidWait is status with what it may say that it waits for: a code of the set, and only while it is PENDING. Both
// sides ask it, because either may be built on another release.
func saidWait(status types.ConnectionStatus) types.ConnectionStatus {
	if status.Status != types.ConnectionStatusPending || !status.WaitsFor.Known() {
		status.WaitsFor = ""
	}
	return status
}

// waitForHost is a connection result for the caller of ctx: a status says what it waits for only to one that reads
// it, and the registered state, which is no check, says nothing of it.
func waitForHost(ctx context.Context, operation string, value any) any {
	status, ok := value.(types.ConnectionStatus)
	if !ok {
		return value
	}
	if operation == connectionStateOperation || !announcesFeature(ctx, resourcev2.FeatureConnectionWait) {
		status.WaitsFor = ""
	}
	return saidWait(status)
}
