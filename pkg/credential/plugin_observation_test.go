package credential //nolint:testpackage // Exercise the shared observation check and authenticated RPC fixture.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type observationStamp struct {
	name     string
	at       *timestamppb.Timestamp
	valid    bool
	wireOnly bool // Go time.Time cannot omit the timestamp or carry unnormalized nanos.
}

func observationStamps() []observationStamp {
	var zero time.Time
	end := time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)
	return []observationStamp{
		{name: "missing", wireOnly: true},
		{name: "go-zero", at: timestamppb.New(zero)},
		{name: "first-nonzero", at: timestamppb.New(zero.Add(time.Nanosecond)), valid: true},
		{name: "epoch", at: &timestamppb.Timestamp{}, valid: true},
		{name: "before-minimum", at: timestamppb.New(zero.Add(-time.Nanosecond))},
		{name: "last-valid", at: timestamppb.New(end.Add(-time.Nanosecond)), valid: true},
		{name: "after-maximum", at: timestamppb.New(end)},
		{name: "negative-nanos", at: &timestamppb.Timestamp{Nanos: -1}, wireOnly: true},
		{name: "excess-nanos", at: &timestamppb.Timestamp{Nanos: int32(time.Second)}, wireOnly: true},
	}
}

func TestObservationTimeBeforeNormalization(t *testing.T) {
	for _, tc := range observationStamps() {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := observationTime(tc.at)
			require.Equal(t, tc.valid, ok)
			if ok {
				require.Equal(t, tc.at.AsTime(), got)
			}
		})
	}
}

type observationReplyCase struct {
	outcome ObservationOutcome
	stamp   observationStamp
}

func TestObserveAndRevokeRequireObservationTime(t *testing.T) {
	outcomes := []ObservationOutcome{ObservationActive, ObservationRevoked, ObservationUnknown, ObservationUnavailable}
	stamps := observationStamps()
	cases := make(map[string]observationReplyCase, len(outcomes)*len(stamps))
	for _, outcome := range outcomes {
		for _, stamp := range stamps {
			cases[string(outcome)+"/"+stamp.name] = observationReplyCase{outcome: outcome, stamp: stamp}
		}
	}
	clock := timeutil.NewFakeClock()
	author := testOpts(clock)
	observe := func(_ context.Context, op LeaseOperation) (Observation, error) {
		tc := cases[op.OperationID]
		return Observation{Outcome: tc.outcome, ObservedAt: tc.stamp.at.AsTime()}, nil
	}
	author.Issuers[0].Observe, author.Issuers[0].Revoke = observe, observe
	frame := func(id string) proto.Message {
		tc := cases[id]
		return &pb.Observation{Version: protocol.Version, Outcome: string(tc.outcome), ObservedAt: tc.stamp.at}
	}
	check := func(t *testing.T, client *PluginClient, bad codes.Code, author bool) {
		t.Run("Observe", func(t *testing.T) { checkObservationReplies(t, client.Observe, cases, bad, author) })
		t.Run("Revoke", func(t *testing.T) { checkObservationReplies(t, client.Revoke, cases, bad, author) })
	}
	checkOutputPeers(t, clock, author, testOpts(clock), frame, check)
}

func checkObservationReplies(
	t *testing.T, call func(context.Context, LeaseOperation) (Observation, error),
	cases map[string]observationReplyCase, invalid codes.Code, author bool,
) {
	t.Helper()
	for id, tc := range cases {
		if tc.stamp.wireOnly && author {
			continue // Only a foreign wire reply can express this defect.
		}
		t.Run(id, func(t *testing.T) {
			op := testOperation()
			op.OperationID = id
			got, err := call(t.Context(), op)
			if !tc.stamp.valid {
				require.Equal(t, invalid, status.Code(err))
				require.Equal(t, Observation{}, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, Observation{Outcome: tc.outcome, ObservedAt: tc.stamp.at.AsTime()}, got)
		})
	}
}
