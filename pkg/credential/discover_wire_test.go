package credential //nolint:testpackage // Exercise the private authenticated host against an unchecked peer.

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestDiscoverAdmitsCandidatesFromWire(t *testing.T) {
	var reply atomic.Pointer[pb.Candidates]
	serve := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if _, ok := req.(*pb.DiscoveryRequest); ok {
			return reply.Load(), nil
		}
		return next(ctx, req)
	}
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	cfg := fixtureConfig{foreign: uncheckedPeer(t, clock, opts), interceptor: serve}
	client := newFixture(t, clock, opts, cfg).client
	handshake(t, client)

	// Candidates.candidates is field 2. The wire does not distinguish its origin in sender storage.
	for _, tc := range []struct {
		name    string
		tag     protowire.Number
		typeID  string
		visible int
		accept  bool
	}{
		{"valid hidden candidate", 2, fixtureType, 0, true},
		{"wrong produced type", 2, "registry.other/v1", 0, false},
		{"over candidate limit", 2, fixtureType, cw.MaxCandidates, false},
		{"unknown field", 3, fixtureType, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hidden := Candidate{Key: "hidden", Metadata: Metadata{Type: tc.typeID, IdentityLabel: "robot"}}
			body, err := proto.Marshal(toCandidate(hidden))
			require.NoError(t, err)
			frame := &pb.Candidates{Version: protocol.Version, Candidates: make([]*pb.Candidate, tc.visible)}
			for i := range frame.GetCandidates() {
				frame.Candidates[i] = toCandidate(Candidate{Key: "robot-" + strconv.Itoa(i), Metadata: hidden.Metadata})
			}
			raw := protowire.AppendBytes(protowire.AppendTag(nil, tc.tag, protowire.BytesType), body)
			frame.ProtoReflect().SetUnknown(raw)
			require.Len(t, frame.GetCandidates(), tc.visible)
			require.Less(t, proto.Size(frame), cw.MaxFrameBytes)
			reply.Store(frame)

			got, err := client.Discover(t.Context(), fixtureIssuer)
			if tc.accept {
				require.NoError(t, err)
				require.Equal(t, []Candidate{hidden}, got)
				return
			}
			require.Nil(t, got)
			s := status.Convert(err)
			require.Equal(t, codes.DataLoss, s.Code())
			require.Empty(t, s.Message())
			require.Empty(t, s.Details())
		})
	}
}
