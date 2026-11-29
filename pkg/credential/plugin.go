// Package credential defines credential schemas, issuers, consumer slots and
// their go-plugin transport. Importing it links the same strict codec as
// importing pkg/sdk. Programs that need only metadata negotiation should
// import pkg/credential/protocol; that leaf does not install a codec.
//
// The server checks callback results against declared types, schemas, limits
// and TTLs, keeps discovery metadata-only, and sanitizes callback errors.
// These checks catch author mistakes, not changes made by the plugin's own
// gRPC interceptors. The host trusts neither: it admits the reply bytes and
// checks the decoded result against its negotiated roles and pinned declarations.
package credential

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// PluginID identifies the credential capability in the lifecycle inventory.
const PluginID = "credential"

// Plugin exposes an immutable manager through go-plugin. Use the zero value on
// the host. Registration and service setup must finish before serving calls.
type Plugin struct {
	plugin.NetRPCUnsupportedPlugin
	Impl *Manager
}

// RegisterPlugin validates and snapshots declarations before installing any
// transport. Register once before Serve. Registration neither binds a channel
// nor grants authority to exchange material.
func RegisterPlugin(p *sdk.Plugin, opts PluginOpts) error {
	if p == nil {
		return errors.New("plugin is nil")
	}
	if _, found := p.GetPluginMap()[PluginID]; found {
		return errors.New("credential capability already registered")
	}
	manager, err := NewManager(p.GetPluginID(), opts)
	if err != nil {
		return err
	}
	p.RegisterCapability(PluginID, &Plugin{Impl: manager})
	return nil
}

// GRPCServer installs pre-decode gates and strict request admission. No
// production binding in this cohort can open the protected-method gate.
// The server validates and sanitizes author callbacks inside the interceptor
// chain. Middleware can replace the request or reply on the plugin's behalf;
// the host independently admits the bytes it receives and checks the contract.
func (p *Plugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	if p.Impl == nil {
		return errors.New("credential manager is nil")
	}
	registerServer(s, &pluginServer{manager: p.Impl, clock: timeutil.RealClock{}})
	return nil
}

// GRPCClient returns the host-side client for this connection. Negotiate and
// read Declarations using the expected installed owner before invoking a role.
func (*Plugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return &PluginClient{clock: timeutil.RealClock{}, rpc: pb.NewCredentialPluginClient(&credentialConn{c})}, nil
}

// Agreement is immutable after its first success; an incompatible renegotiation
// cannot enable a new role or disturb already-admitted concurrent calls.
type agreement struct {
	mu       sync.RWMutex
	features []protocol.Feature
}

func (a *agreement) install(features []protocol.Feature) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.features != nil && !slices.Equal(a.features, features) {
		return classError(codes.FailedPrecondition)
	}
	a.features = features
	return nil
}

func (a *agreement) has(feature protocol.Feature) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Contains(a.features, feature)
}

// channelGate is always closed in production in this slice. A future bind
// must identify the intended peer process and channel, not flip a shared
// listener bit for every peer with a verified certificate. Negotiation is
// process-scoped metadata and is never proof of that identity.
type channelGate struct{ bound bool }

func verifiedPeer(info credentials.AuthInfo) bool {
	tlsInfo, ok := info.(credentials.TLSInfo)
	return ok && len(tlsInfo.State.VerifiedChains) != 0 && len(tlsInfo.State.VerifiedChains[0]) != 0
}

func (g channelGate) admits(ctx context.Context) bool {
	p, ok := peer.FromContext(ctx)
	return g.bound && ok && verifiedPeer(p.AuthInfo)
}

type pluginServer struct {
	pb.UnimplementedCredentialPluginServer
	manager   *Manager
	agreement agreement
	gate      channelGate
	clock     timeutil.Clock
}

// Only the three listed methods are metadata-only. Future RPCs must not
// inherit material access by omission. Check negotiation and authenticated
// bind before gRPC's generated handler even calls the request decoder.
func (s *pluginServer) admitMethod(ctx context.Context, method string) error {
	if method == "Negotiate" {
		return nil
	}
	if !s.agreement.has(protocol.FeatureMaterial) {
		return classError(codes.FailedPrecondition)
	}
	switch method {
	case "Declarations":
		return nil
	case "Discover":
		if s.agreement.has(protocol.FeatureIssuers) {
			return nil
		}
	case "AttachSources":
		return classError(codes.Unimplemented)
	default:
		if !s.gate.admits(ctx) {
			return classError(codes.Unauthenticated)
		}
		switch method {
		case "Validate", "Describe", "Import":
			if s.agreement.has(protocol.FeatureTypes) {
				return nil
			}
		case "Issue", "Renew", "Revoke", "Observe":
			if s.agreement.has(protocol.FeatureIssuers) {
				return nil
			}
		default:
			return classError(codes.Unimplemented)
		}
	}
	return classError(codes.FailedPrecondition)
}

func registerServer(reg grpc.ServiceRegistrar, s *pluginServer) {
	desc := pb.CredentialPlugin_ServiceDesc
	desc.Methods = slices.Clone(desc.Methods)
	for i, method := range desc.Methods {
		desc.Methods[i].Handler = s.guarded(method)
	}
	reg.RegisterService(&desc, s)
}

func (s *pluginServer) guarded(method grpc.MethodDesc) grpc.MethodHandler {
	return func(
		srv any, ctx context.Context, dec func(any) error, outer grpc.UnaryServerInterceptor,
	) (out any, err error) { //nolint:nonamedreturns // Deferred recovery replaces both results.
		clean, span := startServerTrace(ctx, method.MethodName)
		defer func() {
			if recover() != nil {
				out, err = nil, classError(codes.Internal)
			}
			finishCredentialSpan(span, err)
		}()
		if gateErr := s.admitMethod(ctx, method.MethodName); gateErr != nil {
			return nil, gateErr
		}
		return method.Handler(srv, clean, credentialDecoder(dec), s.callbackInterceptor(outer))
	}
}

func credentialDecoder(dec func(any) error) func(any) error {
	return func(v any) error {
		msg, ok := v.(proto.Message)
		if !ok {
			return classError(codes.Internal)
		}
		env := rp.NewTransportEnvelope(msg, false)
		if err := dec(env); err != nil {
			if errorClass(err) == codes.ResourceExhausted {
				return classError(codes.ResourceExhausted)
			}
			return classError(codes.InvalidArgument)
		}
		if env.AdmissionError() != nil {
			return classError(codes.InvalidArgument)
		}
		return nil
	}
}

func (s *pluginServer) callbackInterceptor(outer grpc.UnaryServerInterceptor) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		inputs := requestIssuer(s.manager, req).GetRequires()
		var received time.Time
		switch info.FullMethod {
		case pb.CredentialPlugin_Issue_FullMethodName, pb.CredentialPlugin_Renew_FullMethodName:
			received = s.clock.Now() // Start the TTL horizon before middleware or issuer work.
		}
		// The callback is checked before logging or other middleware sees its return.
		safe := func(call context.Context, in any) (any, error) {
			return s.safeDispatch(call, in, h, requestIssuer(s.manager, in), received)
		}
		if outer == nil {
			return safe(ctx, req)
		}
		out, err := outer(ctx, req, info, safe)
		return out, serverError(err, inputs)
	}
}

// Named results let recovery replace both a partial reply and a panic value.
//
//nolint:nonamedreturns // Panic recovery replaces both results.
func (s *pluginServer) safeDispatch(
	ctx context.Context, in any, handler grpc.UnaryHandler, issuer *pb.Issuer, received time.Time,
) (out any, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, classError(codes.Internal)
		}
	}()
	out, err = handler(linkedLifetime(ctx), in)
	if err != nil {
		return nil, serverError(err, issuer.GetRequires())
	}
	if lease, ok := out.(*pb.IssueResult); ok && !s.admitsLease(issuer, in, lease, received) {
		return nil, classError(codes.Internal)
	}
	msg, ok := out.(proto.Message)
	if !ok || !admitFrame(msg) {
		return nil, classError(codes.Internal)
	}
	return out, nil
}

// admitFrame checks locally built messages, never marshaling an oversized one.
// The receiver independently admits the bytes its peer actually transmits.
func admitFrame(message proto.Message) bool {
	if message == nil || proto.Size(message) > cw.MaxFrameBytes {
		return false
	}
	data, err := proto.Marshal(message)
	defer clear(data)
	return err == nil && rp.ValidateWire(data, message.ProtoReflect().Descriptor()) == nil
}
