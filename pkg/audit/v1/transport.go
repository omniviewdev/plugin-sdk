package audit

import (
	"context"
	"errors"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/auditwire"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	pb "github.com/omniviewdev/plugin-sdk/proto/audit/v1"
)

// RegisterPlugin registers the optional author interface. Declare Capability
// in plugin.yaml as well; the host requires both declaration and advertisement.
func RegisterPlugin(p *sdk.Plugin, provider Provider) error {
	if p == nil || provider == nil {
		return errors.New("audit evidence requires a plugin and provider")
	}
	if p.GetPluginMap()[Capability] != nil {
		return errors.New("audit evidence provider already registered")
	}
	p.RegisterCapability(Capability, &GRPCPlugin{provider: provider})
	return nil
}

// GRPCPlugin is the go-plugin registration. Hosts register its zero value in
// their client maps; authors register through RegisterPlugin.
type GRPCPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	provider Provider
}

func (p *GRPCPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	if p.provider == nil {
		return errors.New("audit evidence provider not registered")
	}
	server := &server{provider: p.provider, active: make(chan struct{}, 4)}
	pb.RegisterAuditEvidenceServer(s, server)
	pb.RegisterAuditEvidenceV1Server(s, server)
	if _, ok := p.provider.(SetupProvider); ok {
		pb.RegisterAuditEvidenceSetupV1Server(s, server)
	}
	return nil
}

func (*GRPCPlugin) GRPCClient(_ context.Context, _ *goplugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	return NewClient(conn), nil
}

type server struct {
	provider Provider
	active   chan struct{}
}

func (s *server) enter(ctx context.Context) error {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return ErrAuthenticationRequired
	}
	tls, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tls.State.VerifiedChains) == 0 || !tls.State.HandshakeComplete {
		return ErrAuthenticationRequired
	}
	if err := ctx.Err(); err != nil {
		return safeRPCError(err)
	}
	select {
	case s.active <- struct{}{}:
		return nil
	default:
		return ErrResourceLimit
	}
}

func (s *server) Describe(ctx context.Context, r *DescribeRequest) (*Description, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer func() { <-s.active }()
	if err := validateDescribe(r); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, RPCTimeout)
	defer cancel()
	d, err := s.provider.Describe(ctx, r)
	if ctx.Err() != nil {
		return nil, safeRPCError(ctx.Err())
	}
	if err != nil {
		return nil, safeRPCError(err)
	}
	if err = validateDescription(r, d); err != nil {
		return nil, err
	}
	return d, nil
}

func (s *server) Query(ctx context.Context, r *QueryRequest) (*Page, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer func() { <-s.active }()
	if err := validateQuery(r); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, RPCTimeout)
	defer cancel()
	out := PageWriter{ctx: ctx, request: r, budget: MaxPageBytes}
	err := s.provider.Query(ctx, r, &out)
	if ctx.Err() != nil {
		return nil, safeRPCError(ctx.Err())
	}
	if err != nil {
		return nil, safeRPCError(err)
	}
	return out.result()
}

// Client is the finite consumer API. It borrows its managed TLS connection;
// the plugin loader owns connection retirement. Each call has independent
// limits and returns a validated page or a safe, typed error, never both.
type Client struct {
	bootstrap pb.AuditEvidenceClient
	query     pb.AuditEvidenceV1Client
	setup     pb.AuditEvidenceSetupV1Client
}

func NewClient(conn grpc.ClientConnInterface) *Client {
	return &Client{bootstrap: pb.NewAuditEvidenceClient(conn), query: pb.NewAuditEvidenceV1Client(conn),
		setup: pb.NewAuditEvidenceSetupV1Client(conn)}
}

func (c *Client) Describe(ctx context.Context, r *DescribeRequest) (*Description, error) {
	if err := validateDescribe(r); err != nil {
		return nil, err
	}
	ctx, cancel := evidenceContext(ctx)
	defer cancel()
	codec := &responseCodec{CodecV2: encoding.GetCodecV2("proto"), limit: MaxDescriptionBytes}
	d, err := c.bootstrap.Describe(ctx, r, grpc.PerRPCCredentials(transportOnly{}), grpc.MaxCallSendMsgSize(MaxRequestBytes),
		grpc.MaxCallRecvMsgSize(MaxDescriptionBytes), grpc.ForceCodecV2(codec))
	if codec.invalid || err == nil && validateDescription(r, d) != nil {
		return nil, ErrIncompatible
	}
	if err != nil {
		return nil, safeRPCError(err)
	}
	return d, nil
}

func (c *Client) Query(ctx context.Context, r *QueryRequest) (*Page, error) {
	if err := validateQuery(r); err != nil {
		return nil, err
	}
	ctx, cancel := evidenceContext(ctx)
	defer cancel()
	codec := &responseCodec{CodecV2: encoding.GetCodecV2("proto"), limit: MaxPageBytes}
	p, err := c.query.Query(ctx, r, grpc.PerRPCCredentials(transportOnly{}), grpc.MaxCallSendMsgSize(MaxRequestBytes),
		grpc.MaxCallRecvMsgSize(MaxPageBytes), grpc.ForceCodecV2(codec))
	if codec.invalid {
		return nil, ErrInvalidEvidence
	}
	if err != nil {
		return nil, safeRPCError(err)
	}
	if err = validatePage(r, p); err != nil {
		return nil, err
	}
	return p, nil
}

func evidenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	// Never transmit owner connection data, caller credentials, or caller
	// metadata to the separately authorized evidence provider.
	return context.WithTimeout(metadata.NewOutgoingContext(ctx, nil), RPCTimeout)
}

type transportOnly struct{}

func (transportOnly) RequireTransportSecurity() bool { return true }
func (transportOnly) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	info, ok := credentials.RequestInfoFromContext(ctx)
	if !ok {
		return nil, ErrAuthenticationRequired
	}
	if _, ok = info.AuthInfo.(credentials.TLSInfo); !ok {
		return nil, ErrAuthenticationRequired
	}
	return nil, nil
}

type responseCodec struct {
	encoding.CodecV2
	limit   int
	invalid bool
}

func (c *responseCodec) Unmarshal(data mem.BufferSlice, v any) error {
	err := auditwire.Decode(data, v.(proto.Message), c.limit)
	c.invalid = err != nil
	return err
}
