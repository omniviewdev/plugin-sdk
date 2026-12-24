package signalsplugin

import (
	"context"
	"sync/atomic"

	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// Server serves a provider on the signals service. It checks each request against the caps of pkg/signals before any
// code of the provider runs, and each answer before it is sent.
type Server struct {
	impl signals.Provider
	// streams is the number of live streams that Open serves at once, which is at most maxServerStreams.
	streams atomic.Int32
	// connections admits the connection of an operation of Configure, and nil when the plugin has none.
	connections resourcev2.ConnectionContextProvider
	// slots names the credential slots that the plugin declared.
	slots func() []string
}

var _ signalspb.SignalsPluginServer = (*Server)(nil)

// ServerOption is what a plugin's process knows of itself that the signals service needs.
type ServerOption func(*Server)

// WithConnections gives the server the registry that admits a connection, which every operation of Configure runs
// under. It takes the place of a provider's own, one that is a resourcev2.ConnectionContextProvider.
func WithConnections(connections resourcev2.ConnectionContextProvider) ServerOption {
	return func(s *Server) { s.connections = connections }
}

// WithCredentialSlots gives the server the names of the credential slots that the plugin declared to the credential
// service. A form that names another slot is refused. names is called for each form, and may return nil.
func WithCredentialSlots(names func() []string) ServerOption {
	return func(s *Server) { s.slots = names }
}

// NewServer returns the server of a provider. It is the handler that RegisterServer installs, without the admission of
// the raw bytes, which a call through gRPC passes first.
func NewServer(impl signals.Provider, options ...ServerOption) *Server {
	s := &Server{impl: impl}
	if own, ok := impl.(resourcev2.ConnectionContextProvider); ok {
		s.connections = own
	}
	for _, option := range options {
		option(s)
	}
	return s
}

// RegisterServer registers the signals service. It keeps the generated service, except that the requests that carry
// data are admitted before generated decoding, so that a refusal reaches the caller as InvalidArgument and no
// provider code has run.
func RegisterServer(registrar grpc.ServiceRegistrar, impl signals.Provider, options ...ServerOption) {
	descriptor := signalspb.SignalsPlugin_ServiceDesc
	descriptor.Methods = append([]grpc.MethodDesc(nil), descriptor.Methods...)
	for i := range descriptor.Methods {
		switch descriptor.Methods[i].MethodName {
		case "Describe":
			descriptor.Methods[i].Handler = admitted("Describe", (*Server).Describe)
		case "Query":
			descriptor.Methods[i].Handler = admitted("Query", (*Server).Query)
		case "Configure":
			descriptor.Methods[i].Handler = admitted("Configure", (*Server).Configure)
		case "FindSources":
			descriptor.Methods[i].Handler = admitted("FindSources", (*Server).FindSources)
		}
	}
	registrar.RegisterService(&descriptor, NewServer(impl, options...))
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
	_, catalog.Configure = s.configurer()
	if err = catalog.ValidatePublished(); err != nil {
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
	if err = response.Validate(); err != nil {
		return nil, answerRefused(err)
	}
	return response.ToProto(), nil
}
