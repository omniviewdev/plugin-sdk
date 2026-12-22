package credential //nolint:testpackage // Exercise the private credential connection and its per-call codec.

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// All transport probes measure the encoded message, not the embedded payload.
func bytesFrame(t *testing.T, data []byte, size int) *wrapperspb.BytesValue {
	t.Helper()
	n := size - protowire.SizeTag(1)
	lengthBytes := protowire.SizeVarint(uint64(n - 1))
	msg := wrapperspb.Bytes(data[:n-lengthBytes])
	require.Equal(t, size, proto.Size(msg))
	return msg
}

type countingCodec struct {
	encoding.CodecV2
	decodes *atomic.Int32
}

func (c countingCodec) Unmarshal(data mem.BufferSlice, v any) error {
	c.decodes.Add(1)
	return c.CodecV2.Unmarshal(data, v)
}

type replyDecodeProbe struct {
	grpc.ClientConnInterface
	decodes atomic.Int32
}

func (p *replyDecodeProbe) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	// Wrap the actual ResponseAdmission codec selected for this RPC, not the process-wide codec.
	for i, opt := range opts {
		if forced, ok := opt.(grpc.ForceCodecV2CallOption); ok {
			opts[i] = grpc.ForceCodecV2(countingCodec{forced.CodecV2, &p.decodes})
		}
	}
	return p.ClientConnInterface.Invoke(ctx, method, in, out, opts...)
}

func TestCredentialReplyLimitPrecedesResponseAdmission(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	data := make([]byte, cw.MaxFrameBytes)
	copy(data, canary)
	at, over := bytesFrame(t, data, cw.MaxFrameBytes), bytesFrame(t, data, cw.MaxFrameBytes+1)
	var foreignReply atomic.Pointer[wrapperspb.BytesValue]
	fixture := newFixture(t, clock, opts, fixtureConfig{
		foreign: uncheckedPeer(t, clock, opts),
		interceptor: func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			if msg := foreignReply.Load(); msg != nil && info.FullMethod == pb.CredentialPlugin_Discover_FullMethodName {
				return msg, nil // A bytes wrapper is not a valid Candidates frame.
			}
			return next(ctx, in)
		},
	})
	handshake(t, fixture.client)
	probe := &replyDecodeProbe{ClientConnInterface: fixture.conn}
	fixture.client.rpc = pb.NewCredentialPluginClient(&credentialConn{ClientConnInterface: probe, client: fixture.client})
	for _, tc := range []struct {
		name    string
		reply   *wrapperspb.BytesValue
		code    codes.Code
		decodes int32
	}{
		{"over-limit", over, codes.ResourceExhausted, 0},
		{"at-limit", at, codes.DataLoss, 1},
		{"valid", nil, codes.OK, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			foreignReply.Store(tc.reply)
			out, err := fixture.client.Discover(t.Context(), fixtureIssuer)
			require.Equal(t, tc.code, status.Code(err))
			require.Equal(t, tc.decodes, probe.decodes.Swap(0))
			if tc.code == codes.OK {
				require.Len(t, out, 1)
			} else {
				require.Nil(t, out)
				require.EqualError(t, err, tc.code.String())
				st := status.Convert(err)
				require.Empty(t, st.Message())
				require.Empty(t, st.Proto().GetDetails())
			}
		})
	}
	// Explicit per-call options cannot relax the terminal boundary either.
	foreignReply.Store(over)
	in := &pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer}
	_, err := fixture.client.rpc.Discover(t.Context(), in, grpc.MaxCallRecvMsgSize(4<<20))
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Zero(t, probe.decodes.Load())
}

// Replace an already-admitted small request to exercise the host's gRPC send
// limit, independently of both local admission and the peer's receive policy.
type replacedFrameConn struct {
	grpc.ClientConnInterface
	frame *pb.TypedMaterial
}

func (c replacedFrameConn) Invoke(ctx context.Context, method string, _ any, out any, opts ...grpc.CallOption) error {
	return c.ClientConnInterface.Invoke(ctx, method, c.frame, out, opts...)
}

func TestCredentialRequestFrameLimits(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	var calls atomic.Int32
	opts.Types[0].Validate = func(context.Context, Material) error { calls.Add(1); return nil }
	value := make([]byte, cw.MaxMaterialBytes)
	copy(value, canary)
	material := Bearer(value)
	for i := 1; i < cw.MaxFrameBytes/cw.MaxMaterialBytes; i++ {
		name := "field" + strconv.Itoa(i)
		opts.Types[0].Fields = append(opts.Types[0].Fields, Field{Name: name})
		material[name] = value
	}
	f := newFixture(t, clock, opts, fixtureConfig{bound: true})
	handshake(t, f.client)
	in := &pb.TypedMaterial{
		Version: contract.CredentialWire, TypeId: fixtureType, Material: &pb.Material{Fields: material},
	}
	n := len(value) - (proto.Size(in) - cw.MaxFrameBytes)
	material["token"] = value[:n]
	require.Equal(t, cw.MaxFrameBytes, proto.Size(in))
	_, err := f.wire.Validate(t.Context(), in)
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Swap(0))

	// Each field still fits. Only the full frame crosses the credential budget.
	material["token"] = value[:n+1]
	require.Equal(t, cw.MaxFrameBytes+1, proto.Size(in))
	for _, callOpts := range [][]grpc.CallOption{nil, {grpc.UseCompressor(gzip.Name)}} {
		_, err = f.wire.Validate(t.Context(), in, callOpts...)
		st := status.Convert(err)
		require.Equal(t, codes.InvalidArgument, st.Code()) // Admission after receipt, not a gRPC size abort.
		require.Empty(t, st.Message())
		require.Empty(t, st.Proto().GetDetails())
		require.Zero(t, calls.Load())
	}

	transport := &credentialConn{ClientConnInterface: replacedFrameConn{f.conn, in}, client: f.client}
	f.client.rpc = pb.NewCredentialPluginClient(transport)
	err = f.client.Validate(t.Context(), fixtureType, testMaterial())
	require.EqualError(t, err, codes.ResourceExhausted.String()) // The host did not send the oversized frame.
	require.Empty(t, status.Convert(err).Message())
	require.Empty(t, status.Convert(err).Proto().GetDetails())
	require.Zero(t, calls.Load())
}
