package signalsplugin

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// Server serves a provider on the signals service. It checks each request against the caps of pkg/signals before any
// code of the provider runs, and each answer before it is sent.
type Server struct {
	impl signals.Provider
}

var _ signalspb.SignalsPluginServer = (*Server)(nil)

// NewServer returns the server of a provider. It is the handler that RegisterServer installs, without the admission of
// the raw bytes, which a call through gRPC passes first.
func NewServer(impl signals.Provider) *Server { return &Server{impl: impl} }

// RegisterServer registers the signals service. It keeps the generated service, except that the requests that carry
// data are admitted before generated decoding, so that a refusal reaches the caller as InvalidArgument and no
// provider code has run.
func RegisterServer(registrar grpc.ServiceRegistrar, impl signals.Provider) {
	descriptor := signalspb.SignalsPlugin_ServiceDesc
	descriptor.Methods = append([]grpc.MethodDesc(nil), descriptor.Methods...)
	for i := range descriptor.Methods {
		switch descriptor.Methods[i].MethodName {
		case "Describe":
			descriptor.Methods[i].Handler = admitted("Describe", (*Server).Describe)
		case "Query":
			descriptor.Methods[i].Handler = admitted("Query", (*Server).Query)
		}
	}
	registrar.RegisterService(&descriptor, NewServer(impl))
}

// Describe answers a request for the signals of a connection. The request is read with the caps, checked, and only then
// given to the provider, and the catalog that it returns is checked before it is sent: a catalog that breaks the
// contract is the provider's Internal error and never a catalog on the wire.
func (s *Server) Describe(ctx context.Context, m *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
	request, err := signals.DescribeRequestFromProto(m)
	if err == nil {
		err = request.Validate()
	}
	if err != nil {
		return nil, requestRefused(err)
	}
	catalog, err := s.impl.Describe(ctx, request)
	if err != nil {
		return nil, providerStatus(err)
	}
	if err := catalog.Validate(); err != nil {
		return nil, answerRefused(err)
	}
	return catalog.ToProto(), nil
}

// Query answers a read. The deadline of the request is the provider's deadline, and the end of the call, by the host or
// by its own context, ends the provider's. The response is checked before it is sent, as a catalog is.
func (s *Server) Query(ctx context.Context, m *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
	request, err := signals.QueryRequestFromProto(m)
	if err == nil {
		err = request.Validate()
	}
	if err != nil {
		return nil, requestRefused(err)
	}
	ctx, cancel := context.WithTimeout(ctx, request.Deadline)
	defer cancel()
	response, err := s.impl.Query(ctx, request)
	if err != nil {
		return nil, providerStatus(err)
	}
	if err := response.Validate(); err != nil {
		return nil, answerRefused(err)
	}
	return response.ToProto(), nil
}

// Open is the stream of live sessions, which a later change serves. Until then every plugin answers that it does not,
// which the host reads as unsupported.
func (s *Server) Open(signalspb.SignalsPlugin_OpenServer) error {
	return status.Error(codes.Unimplemented, signals.FailUnsupported.Sentence())
}
