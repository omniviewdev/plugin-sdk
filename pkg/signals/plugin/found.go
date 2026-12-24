package signalsplugin

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

var _ signals.SourceFinder = (*Client)(nil)

// FindSources asks the provider what a connection holds that looks like a data source. A provider that is no
// signals.SourceFinder, and one of a plugin that has no registry of connections, is never called and is answered
// Unimplemented. The call runs under the admission of the connection, as Configure does, sources over
// signals.MaxFoundSources are left out, and the answer is checked before it is sent.
func (s *Server) FindSources(
	ctx context.Context, m *signalspb.FindSourcesRequest,
) (*signalspb.FindSourcesResponse, error) {
	finder, ok := s.impl.(signals.SourceFinder)
	if !ok || s.connections == nil {
		return nil, status.Error(codes.Unimplemented, signals.FailUnsupported.Sentence())
	}
	request, err := signals.FindSourcesRequestFromProto(m)
	if err == nil {
		err = request.Validate()
	}
	if err != nil {
		return nil, requestRefused(err)
	}
	ctx, cancel := context.WithTimeout(ctx, request.Deadline)
	defer cancel()

	var found signals.FoundSources
	var refused error // The status of the call, which the registry is not told of.
	err = s.connections.WithConnection(ctx, resourcev2.AccessRoute{Connection: request.Connection},
		func(admitted context.Context, _ types.Connection) error {
			found, refused = finder.FindSources(admitted, request)
			return nil
		})
	if refused != nil {
		return nil, providerStatus(refused)
	}
	if err != nil {
		return nil, admissionStatus(err)
	}
	found.Sources = found.Sources[:min(len(found.Sources), signals.MaxFoundSources)]
	if err = found.Validate(); err != nil {
		return nil, answerRefused(err)
	}
	return found.ToProto(), nil
}

// FindSources asks the plugin what a connection holds, and returns an answer that passes FoundSources.Validate. A
// plugin that serves none, or was built before the call, answers Unimplemented.
func (c *Client) FindSources(
	ctx context.Context, request signals.FindSourcesRequest,
) (signals.FoundSources, error) {
	if err := request.Validate(); err != nil {
		return signals.FoundSources{}, requestRefused(err)
	}
	reply := &replyCodec{}
	out, err := c.client.FindSources(callContext(ctx), request.ToProto(), options(reply)...)
	if err != nil {
		return signals.FoundSources{}, callStatus(err)
	}
	if reply.err != nil {
		return signals.FoundSources{}, answerRefused(reply.err)
	}
	found, err := signals.FoundSourcesFromProto(out)
	if err == nil {
		err = found.Validate()
	}
	if err != nil {
		return signals.FoundSources{}, answerRefused(err)
	}
	return found, nil
}
