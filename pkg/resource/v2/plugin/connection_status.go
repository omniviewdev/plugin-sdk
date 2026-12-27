package plugin

import (
	"context"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const connectionStartOperation = "start"

// saidStatus is status with what the answer to operation may say beside its state: what it waits for, a code of the
// set and only while it is PENDING, and where its client came from, a code of the set and only for a start. Both
// sides ask it, because either may be built on another release.
func saidStatus(operation string, status types.ConnectionStatus) types.ConnectionStatus {
	if status.Status != types.ConnectionStatusPending || !status.WaitsFor.Known() {
		status.WaitsFor = ""
	}
	if operation != connectionStartOperation || !status.Client.Known() {
		status.Client = ""
	}
	return status
}

// statusForHost is a connection result for the caller of ctx: a status says what it waits for, and where its client
// came from, only to one that reads it, and the registered state, which is no check, says nothing of a wait.
func statusForHost(ctx context.Context, operation string, value any) any {
	status, ok := value.(types.ConnectionStatus)
	if !ok {
		return value
	}
	if operation == connectionStateOperation || !announcesFeature(ctx, resourcev2.FeatureConnectionWait) {
		status.WaitsFor = ""
	}
	if !announcesFeature(ctx, resourcev2.FeatureConnectionClient) {
		status.Client = ""
	}
	return saidStatus(operation, status)
}
