package signalsplugin

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

var _ signals.Configurer = (*Client)(nil)

// Configure does one operation on the settings of a connection. A provider that is no signals.Configurer is never
// called and is answered Unimplemented.
//
// The form of the provider is what a datasource is held to: it is read from the provider before a datasource is saved
// or tested, and the values that it does not accept never reach the operation. The answer is checked before it is sent,
// against the request and against the form. No session is told of a change.
func (s *Server) Configure(
	ctx context.Context, m *signalspb.ConfigureRequest,
) (*signalspb.ConfigureResponse, error) {
	configurer, ok := s.impl.(signals.Configurer)
	if !ok {
		return nil, status.Error(codes.Unimplemented, signals.FailUnsupported.Sentence())
	}
	request, err := signals.ConfigureRequestFromProto(m)
	if err == nil {
		err = request.Validate()
	}
	if err != nil {
		return nil, requestRefused(err)
	}
	ctx, cancel := context.WithTimeout(ctx, request.Deadline)
	defer cancel()

	var form *signals.Form
	if request.Save != nil || request.List != nil || request.Test != nil {
		if form, err = readForm(ctx, configurer, request); err != nil {
			return nil, err
		}
		if err = checkValues(form, request); err != nil {
			return nil, requestRefused(err)
		}
	}
	response, err := configurer.Configure(ctx, request)
	if err != nil {
		return nil, providerStatus(err)
	}
	if err = response.Validate(request); err != nil {
		return nil, answerRefused(err)
	}
	if form != nil {
		if err = form.CheckResponse(response); err != nil {
			return nil, answerRefused(err)
		}
	}
	return response.ToProto(), nil
}

// readForm asks the provider for the form of the connection of the request. The error is the status of the call.
func readForm(
	ctx context.Context, configurer signals.Configurer, request signals.ConfigureRequest,
) (*signals.Form, error) {
	ask := signals.ConfigureRequest{
		Connection: request.Connection, Deadline: request.Deadline, Settings: &signals.ReadSettings{},
	}
	response, err := configurer.Configure(ctx, ask)
	if err != nil {
		return nil, providerStatus(err)
	}
	if err = response.Validate(ask); err != nil {
		return nil, answerRefused(err)
	}
	return response.Settings, nil
}

// checkValues holds the datasource that a request saves or tests to the form. A test of a saved datasource holds none.
func checkValues(form *signals.Form, request signals.ConfigureRequest) error {
	switch {
	case request.Save != nil:
		return form.Check(*request.Save)
	case request.Test != nil && !request.Test.ByID():
		return form.Check(*request.Test)
	}
	return nil
}

// Configure asks the plugin for one operation on the settings of a connection, and returns the response that passes
// ConfigureResponse.Validate. A plugin that was built before the operation, or whose provider has no settings,
// answers Unimplemented.
func (c *Client) Configure(
	ctx context.Context, request signals.ConfigureRequest,
) (signals.ConfigureResponse, error) {
	if err := request.Validate(); err != nil {
		return signals.ConfigureResponse{}, requestRefused(err)
	}
	reply := &replyCodec{}
	out, err := c.client.Configure(callContext(ctx), request.ToProto(), options(reply)...)
	if err != nil {
		return signals.ConfigureResponse{}, callStatus(err)
	}
	if reply.err != nil {
		return signals.ConfigureResponse{}, answerRefused(reply.err)
	}
	response, err := signals.ConfigureResponseFromProto(out)
	if err == nil {
		err = response.Validate(request)
	}
	if err != nil {
		return signals.ConfigureResponse{}, answerRefused(err)
	}
	return response, nil
}
