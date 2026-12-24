package signalsplugin

import (
	"context"
	"net/url"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

var _ signals.Configurer = (*Client)(nil)

// configurer returns the provider's settings, when the plugin serves Configure: its provider has them, and the plugin
// has a registry that admits a connection.
func (s *Server) configurer() (signals.Configurer, bool) {
	configurer, ok := s.impl.(signals.Configurer)
	return configurer, ok && s.connections != nil
}

// Configure does one operation on the settings of a connection. A provider that is no signals.Configurer, and one of a
// plugin that has no registry of connections, is never called and is answered Unimplemented.
//
// The operation runs under the admission of the connection of the request (WithConnection), so that a connection that
// the plugin has not started is refused. The form of the provider is what a datasource is held to: it is read from the
// provider before a datasource is saved or tested, and the values that it does not accept never reach the operation.
// The form names only slots that the plugin declared, and a datasource whose slot is pinned to origins is saved only
// with URLs of them. A test of values that are not saved reaches the provider with no id and no slot, unless it is one
// with a sign-in (signals.Datasource.WithSignIn): then it passes Form.CheckSignInTest and CheckPins, and one with none
// passes Form.CheckTest. A datasource
// that is saved passes Form.CheckSave and CheckPins. The answer is checked before it is sent, against the request and
// against the form. No session is told of a change.
func (s *Server) Configure(
	ctx context.Context, m *signalspb.ConfigureRequest,
) (*signalspb.ConfigureResponse, error) {
	configurer, ok := s.configurer()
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

	var response signals.ConfigureResponse
	var refused error // The status of the operation, which the registry is not told of.
	err = s.connections.WithConnection(ctx, resourcev2.AccessRoute{Connection: request.Connection},
		func(admitted context.Context, _ types.Connection) error {
			response, refused = s.operate(admitted, configurer, request)
			return nil
		})
	if refused != nil {
		return nil, refused
	}
	if err != nil {
		return nil, admissionStatus(err)
	}
	return response.ToProto(), nil
}

// operate does the operation of an admitted request. The error is the status of the call.
func (s *Server) operate(
	ctx context.Context, configurer signals.Configurer, request signals.ConfigureRequest,
) (signals.ConfigureResponse, error) {
	var none signals.ConfigureResponse
	var form *signals.Form
	if request.Save != nil || request.List != nil || request.Test != nil {
		var err error
		if form, err = s.readForm(ctx, configurer, request); err != nil {
			return none, err
		}
		if err = checkDestination(form, request); err != nil {
			return none, requestRefused(err)
		}
	}
	bare := request.Test != nil && !request.Test.ByID() && !request.Test.WithSignIn()
	if bare {
		// With no id and no slot the provider has no credential to find.
		request.Test = &signals.Datasource{Name: request.Test.Name, Values: request.Test.Values, Type: request.Test.Type}
	}
	response, err := configurer.Configure(ctx, request)
	if err != nil {
		return none, providerStatus(err)
	}
	if bare && response.Test != nil {
		response.Test = uncredentialed(response.Test)
	}
	if form != nil {
		if response, err = form.Conform(response); err != nil {
			return none, answerRefused(err)
		}
		response = offeredOnly(form, request, response)
	}
	if err = response.Validate(request); err != nil {
		return none, answerRefused(err)
	}
	if response.Settings != nil {
		if err = s.checkSlots(response.Settings); err != nil {
			return none, answerRefused(err)
		}
	}
	return response, nil
}

// readForm asks the provider for the form of the connection of the request. The error is the status of the call.
func (s *Server) readForm(
	ctx context.Context, configurer signals.Configurer, request signals.ConfigureRequest,
) (*signals.Form, error) {
	ask := signals.ConfigureRequest{
		Connection: request.Connection, Deadline: request.Deadline, Settings: &signals.ReadSettings{},
	}
	response, err := configurer.Configure(ctx, ask)
	if err != nil {
		return nil, providerStatus(err)
	}
	if err = response.Validate(ask); err == nil {
		err = s.checkSlots(response.Settings)
	}
	if err != nil {
		return nil, answerRefused(err)
	}
	return response.Settings, nil
}

// offeredOnly returns the answer with no values offered by a test for a setting that is offered none: a URL, or one
// that the form, or the type that is tested, does not have. The answer that it is given is not changed.
func offeredOnly(
	form *signals.Form, request signals.ConfigureRequest, response signals.ConfigureResponse,
) signals.ConfigureResponse {
	if request.Test == nil || response.Test == nil || response.Test.Choices == nil ||
		form.Offerable(request.Test.Type, response.Test.Choices.Field) {
		return response
	}
	test := *response.Test
	test.Choices = nil
	response.Test = &test
	return response
}

// fieldSlots is the Field of an Error about a credential slot of a form.
const fieldSlots = "credential_slots"

// checkSlots holds a form to what the plugin declared to the credential service, and each pin to an origin and to a
// field of SettingURL that it can be compared with.
func (s *Server) checkSlots(form *signals.Form) error {
	hasURL := slices.ContainsFunc(form.Fields, func(f signals.SettingField) bool { return f.Type == signals.SettingURL })
	var declared []string
	if len(form.CredentialSlots) > 0 && s.slots != nil {
		declared = s.slots()
	}
	for i, slot := range form.CredentialSlots {
		if !slices.Contains(declared, slot.Name) {
			return &signals.Error{
				Rule: signals.RuleSetting, Field: fieldSlots, Row: i,
				Detail: "the form names a credential slot that the plugin did not declare",
			}
		}
		if len(slot.Origins) > 0 && !hasURL {
			return &signals.Error{
				Rule: signals.RuleSetting, Field: fieldSlots, Row: i,
				Detail: "a slot is pinned to origins and the form has no URL to compare with them",
			}
		}
		for _, pin := range slot.Origins {
			if _, err := credential.Origin(pin); err != nil {
				return &signals.Error{
					Rule: signals.RuleSetting, Field: fieldSlots, Row: i,
					Detail: "a slot is pinned to what is no origin",
				}
			}
		}
	}
	return nil
}

// checkDestination holds the datasource that a request saves or tests to the form, and one that a credential is sent
// to, which is one that is saved or tested with a sign-in, to the pins of its slot. A test of a saved datasource holds
// no datasource.
func checkDestination(form *signals.Form, request signals.ConfigureRequest) error {
	switch {
	case request.Save != nil:
		if err := form.CheckSave(*request.Save); err != nil {
			return err
		}
		return CheckPins(*form, *request.Save)
	case request.Test != nil && !request.Test.ByID():
		if !request.Test.WithSignIn() {
			return form.CheckTest(*request.Test)
		}
		if err := form.CheckSignInTest(*request.Test); err != nil {
			return err
		}
		return CheckPins(*form, *request.Test)
	}
	return nil
}

// CheckPins refuses a URL of a datasource that is of no origin that its credential slot is pinned to. A datasource
// with no slot, and one of a slot with no pins, may use any origin. The form is valid, and the datasource is one that
// Form.CheckSave or Form.CheckSignInTest accepts: a host runs one of them and this before it lets a sign-in be sent,
// whatever the plugin checks. The refusal is a *signals.Error of the rule signals.RuleSetting that holds no text of
// either.
func CheckPins(form signals.Form, d signals.Datasource) error {
	slot := slices.IndexFunc(form.CredentialSlots, func(s signals.CredentialSlot) bool {
		return s.Name == d.CredentialSlot
	})
	if slot < 0 || len(form.CredentialSlots[slot].Origins) == 0 {
		return nil
	}
	pinned := make([]string, 0, len(form.CredentialSlots[slot].Origins))
	for _, pin := range form.CredentialSlots[slot].Origins {
		claim, err := credential.Origin(pin)
		if err != nil {
			return &signals.Error{
				Rule: signals.RuleSetting, Field: fieldSlots, Row: slot,
				Detail: "a slot is pinned to what is no origin",
			}
		}
		pinned = append(pinned, claim.Value)
	}
	for i, value := range d.Values {
		isURL := slices.ContainsFunc(form.Fields, func(f signals.SettingField) bool {
			return f.Name == value.Name && f.Type == signals.SettingURL
		})
		if !isURL || value.Value == "" {
			continue
		}
		u, err := url.Parse(value.Value)
		if err == nil {
			var claim credential.Claim
			if claim, err = credential.Origin(u.Scheme + "://" + u.Host); err == nil && slices.Contains(pinned, claim.Value) {
				continue
			}
		}
		return &signals.Error{
			Rule: signals.RuleSetting, Field: "values", Row: i,
			Detail: "a URL is of no origin that the credential slot of the datasource is pinned to",
		}
	}
	return nil
}

// uncredentialed returns what a test of values that are not saved may say, which sent no credential: a source that
// refused for want of one was reached, a failure is a source that was not, and a setting that is required or wrong is
// invalid. A sign-in that was not sent was neither refused nor accepted, so that step is skipped. Only a test that
// passed has a sample. The values that an anonymous source offers are kept, and none of one that did not answer or
// wanted a sign-in.
func uncredentialed(r *signals.TestResult) *signals.TestResult {
	out := &signals.TestResult{}
	refusedOnly := len(r.Issues) > 0
	for _, issue := range r.Issues[:min(len(r.Issues), signals.MaxSettingFields)] {
		switch issue.Code {
		case signals.IssueUnauthorized:
			continue
		case signals.IssueFailed:
			issue.Code = signals.IssueUnreachable
		case signals.IssueRequired:
			issue.Code = signals.IssueInvalid
		case signals.IssueInvalid, signals.IssueUnreachable:
		}
		refusedOnly = false
		out.Issues = append(out.Issues, issue)
	}
	out.OK = len(out.Issues) == 0 && (r.OK || refusedOnly)
	if !out.OK && len(out.Issues) == 0 {
		out.Issues = []signals.SettingIssue{{Code: signals.IssueUnreachable}}
	}
	if !slices.ContainsFunc(r.Checks, func(c signals.TestCheck) bool {
		return c.Result == signals.CheckFailed && c.Step != signals.CheckHasData
	}) {
		out.Choices = r.Choices
	}
	out.Checks = slices.Clone(r.Checks)
	for i, check := range out.Checks {
		if check.Step == signals.CheckSignedIn {
			out.Checks[i].Result = signals.CheckSkipped
		}
	}
	if out.OK {
		out.Sample = r.Sample
	}
	return out
}

// admissionStatus returns the status of a connection that the registry did not admit, or retired while the operation
// ran. It says the kind and nothing of the registry's text.
func admissionStatus(err error) error {
	switch resourcev2.ErrorCode(err) {
	case "NOT_FOUND":
		return providerStatus(signals.NotFound(err))
	case "CONNECTION_ERROR", "CONNECTION_NOT_STARTED":
		return providerStatus(signals.Unavailable(err))
	}
	return providerStatus(err)
}

// Configure asks the plugin for one operation on the settings of a connection, and returns the response that passes
// ConfigureResponse.Validate.
//
// It is not sent to a plugin that has said in a catalog that it does not serve it (Catalog.Configure), which one built
// before the operation always does: such a call is answered here with Unimplemented. A client that has read no catalog
// reads that of the connection first. A catalog that fails says nothing, and the request is sent: a person mends a
// broken datasource with it, and a plugin that does not know the method answers Unimplemented and does nothing.
func (c *Client) Configure(
	ctx context.Context, request signals.ConfigureRequest,
) (signals.ConfigureResponse, error) {
	if err := request.Validate(); err != nil {
		return signals.ConfigureResponse{}, requestRefused(err)
	}
	if c.configures.Load() == configureUnknown {
		_, err := c.Describe(ctx, signals.DescribeRequest{Connection: request.Connection})
		if c.configures.Load() == configureUnknown && status.Code(err) == codes.Unimplemented {
			return signals.ConfigureResponse{}, err
		}
	}
	if c.configures.Load() == configureNotServed {
		return signals.ConfigureResponse{}, status.Error(codes.Unimplemented, signals.FailUnsupported.Sentence())
	}
	// The unit of the recipe of a preview is of the evaluators, as that of a query's is.
	if preview := request.Preview; preview != nil && hasUnit(preview.Recipe) {
		evaluates, err := c.peerEvaluates(ctx, request.Connection)
		if err != nil {
			return signals.ConfigureResponse{}, err
		}
		if !evaluates {
			sent := *preview
			sent.Recipe.Unit = ""
			request.Preview = &sent
		}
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
		response = response.Redacted()
		err = response.Validate(request)
	}
	if err != nil {
		return signals.ConfigureResponse{}, answerRefused(err)
	}
	return c.offered(ctx, request, response), nil
}

// offered holds the values that a test offers to the form, which is read for it, as the plugin's server does. With no
// form to hold them to, they are left out.
func (c *Client) offered(
	ctx context.Context, request signals.ConfigureRequest, response signals.ConfigureResponse,
) signals.ConfigureResponse {
	if response.Test == nil || response.Test.Choices == nil {
		return response
	}
	settings, err := c.Configure(ctx, signals.ConfigureRequest{
		Connection: request.Connection, Deadline: request.Deadline, Settings: &signals.ReadSettings{},
	})
	if err != nil {
		test := *response.Test
		test.Choices = nil
		response.Test = &test
		return response
	}
	return offeredOnly(settings.Settings, request, response)
}

// What a client knows of whether its plugin serves Configure.
const (
	configureUnknown int32 = iota
	configureServed
	configureNotServed
)

// heard notes what a catalog of the plugin says of Configure.
func (c *Client) heard(served bool) {
	if served {
		c.configures.Store(configureServed)
		return
	}
	c.configures.Store(configureNotServed)
}
