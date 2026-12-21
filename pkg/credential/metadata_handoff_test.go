package credential //nolint:testpackage // Exercise actual middleware ownership and the raw server handoff.

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestMetadataReplyOwnershipAndContract(t *testing.T) {
	modes := []string{"live-replacement", "error-with-borrowed-bytes", "wrong-type", "wrong-version", "changed-at-export",
		"hidden-version", "hidden-at-export"}
	for _, method := range []string{
		pb.CredentialPlugin_Negotiate_FullMethodName, pb.CredentialPlugin_Declarations_FullMethodName,
		pb.CredentialPlugin_Discover_FullMethodName, pb.CredentialBinding_Bind_FullMethodName,
	} {
		for _, mode := range modes {
			t.Run(method[strings.LastIndexByte(method, '/')+1:]+"/"+mode, func(t *testing.T) {
				checkMetadataReply(t, method, mode)
			})
		}
	}
}

// Use a fresh, caller-owned message even for the positive control. A legitimate
// middleware rewrite need not call the original provider or return its pointer.
func replacementMetadata(method string) proto.Message {
	switch method {
	case pb.CredentialPlugin_Negotiate_FullMethodName:
		return &pb.Features{Version: contract.CredentialWire, Features: []string{string(protocol.FeatureMaterial)}}
	case pb.CredentialPlugin_Declarations_FullMethodName:
		return &pb.Inventory{
			Version: contract.CredentialWire, Slots: []*pb.Slot{{Name: "rewrite", Accepts: []string{TypeBearer}}},
		}
	case pb.CredentialPlugin_Discover_FullMethodName:
		return &pb.Candidates{Version: contract.CredentialWire, Candidates: []*pb.Candidate{{IssuerKey: "rewrite",
			Metadata: &pb.Metadata{TypeId: fixtureType, IdentityLabel: "reviewed"}}}}
	default:
		return versionFrame()
	}
}

func replaceMetadataVersion(m proto.Message) {
	r := m.ProtoReflect()
	r.Set(r.Descriptor().Fields().ByName("version"), protoreflect.ValueOfUint32(contract.CredentialWire+1))
}

func hideMetadataVersion(m proto.Message) {
	field := protowire.AppendTag(nil, 1, protowire.VarintType)
	m.ProtoReflect().SetUnknown(protowire.AppendVarint(field, uint64(contract.CredentialWire)+1))
}

func metadataWireCall(t *testing.T, method string, f *brokerFixture) refusalWireResult {
	t.Helper()
	call := serverRefusalCase{method: method, request: versionFrame()}
	switch method {
	case pb.CredentialPlugin_Negotiate_FullMethodName:
		call.request = &pb.Features{Version: contract.CredentialWire, Features: offered(testRoles())}
	case pb.CredentialPlugin_Discover_FullMethodName:
		call.request = &pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer}
	case pb.CredentialBinding_Bind_FullMethodName:
		raw := &rawBindCapture{CredentialBindingClient: pb.NewCredentialBindingClient(f.conn), auth: f.client.capturePrimary}
		f.client.bindRPC = raw
		stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
		if stop != nil {
			t.Cleanup(stop)
		}
		if raw.err == nil && raw.reply == nil {
			return refusalWireResult{err: err} // Never confuse a local setup refusal with the actual wire status.
		}
		return refusalWireResult{frame: raw.reply != nil, err: raw.err, trailer: raw.trailer}
	}
	return call.raw(t.Context(), f.conn)
}

func checkMetadataReply(t *testing.T, method, mode string) {
	t.Helper()
	var attempt atomic.Pointer[ownershipAttempt]
	secret := []byte(canary)
	borrowed := &pb.LeaseReply{Version: contract.CredentialWire, Material: &pb.Material{Fields: Material{"token": secret}}}
	returned := replacementMetadata(method)
	intercept := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod != method || attempt.Load() == nil {
			return next(ctx, req)
		}
		if method == pb.CredentialBinding_Bind_FullMethodName {
			if _, err := next(ctx, req); err != nil { // A version cannot stand in for the actual authenticated bind.
				return nil, err
			}
		}
		switch mode {
		case "error-with-borrowed-bytes":
			return borrowed, classError(codes.PermissionDenied)
		case "wrong-type":
			return borrowed, nil
		case "wrong-version":
			replaceMetadataVersion(returned)
		case "hidden-version":
			hideMetadataVersion(returned)
		}
		return returned, nil
	}
	clock := timeutil.NewFakeClock()
	cfg := brokerConfig{fixtureConfig: fixtureConfig{interceptor: intercept}, stats: ownershipStats{method, &attempt}}
	f := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
	handshake(t, f.client)
	require.Nil(t, f.manager.callbackClient(), "ordinary metadata must not require a bind")
	a := &ownershipAttempt{done: make(chan struct{})}
	attempt.Store(a)
	entered, resume := holdServerRefusal(t, method)
	defer resume()
	result := make(chan refusalWireResult, 1)
	go func() { result <- metadataWireCall(t, method, f) }()
	span := awaitValue(t, entered, "metadata server export")
	before := codes.OK
	switch mode {
	case "error-with-borrowed-bytes":
		before = codes.PermissionDenied
	case "wrong-type", "wrong-version", "hidden-version":
		before = codes.Internal
	case "changed-at-export":
		replaceMetadataVersion(returned)
	case "hidden-at-export":
		hideMetadataVersion(returned)
	}
	require.Equal(t, []attribute.KeyValue{attribute.Int(codeAttribute, int(before))}, span.Attributes())
	resume()
	wire := awaitValue(t, result, "metadata handoff")
	awaitSignal(t, a.done, "matching server RPC completed")
	if mode == "live-replacement" {
		require.True(t, wire.frame)
		require.Same(t, returned, a.sent, "ordinary middleware retains its unchanged success path")
	} else {
		want := codes.Internal
		if mode == "error-with-borrowed-bytes" {
			want = codes.PermissionDenied
		}
		wire.check(t, want)
		require.Nil(t, a.sent, "server emitted a payload before the error")
	}
	require.Equal(t, []byte(canary), secret)
	require.Equal(t, []byte(canary), borrowed.GetMaterial().GetFields()["token"])
}
