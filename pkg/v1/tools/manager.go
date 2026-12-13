// Package tools defines plugin tools, validates their descriptors, and exposes
// tool discovery and calls over the plugin gRPC transport.
package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

var (
	// ErrToolNotFound is returned when no tool has the requested name.
	ErrToolNotFound = errors.New("tool not found")
	// ErrConnectionRequired is returned when a connection-scoped tool is
	// called without an explicit, nonempty body route.
	ErrConnectionRequired = errors.New("tool requires a connection")
)

var toolIDPattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// Manager holds the registered tools and dispatches calls to them.
type Manager struct {
	catalog            []sdkaction.Descriptor
	tools              map[string]registeredTool
	connectionProvider resourcev2.ConnectionContextProvider
	hostConnections    *hostconnections.Binding
}

type registeredTool struct {
	descriptor    *sdkaction.Descriptor
	handler       Handler
	digest        string
	input, output *sdkaction.Validator
}

var _ Provider = (*Manager)(nil)

// NewManager validates and owns immutable copies of the registered descriptors.
func NewManager(_ logging.Logger, opts PluginOpts) (*Manager, error) {
	if err := validateToolCatalogCount(len(opts.Tools)); err != nil {
		return nil, err
	}
	catalog := make([]sdkaction.Descriptor, len(opts.Tools))
	for i := range opts.Tools {
		if opts.Tools[i].Handler == nil {
			return nil, fmt.Errorf("tool %q: handler is nil", opts.Tools[i].ID)
		}
		catalog[i] = opts.Tools[i].Descriptor
	}
	if err := ValidateCatalog(catalog); err != nil {
		return nil, err
	}
	m := &Manager{catalog: catalog, tools: make(map[string]registeredTool, len(catalog))}
	for i := range catalog {
		d := &catalog[i]
		digest, err := sdkaction.DescriptorDigest(*d)
		if err != nil {
			return nil, fmt.Errorf("tool %q: %w", d.ID, err)
		}
		input, err := sdkaction.CompileSchema(*d.ParamsSchema)
		if err != nil {
			return nil, fmt.Errorf("tool %q parameters: %w", d.ID, err)
		}
		var output *sdkaction.Validator
		if d.OutputSchema != nil {
			output, err = sdkaction.CompileSchema(*d.OutputSchema)
			if err != nil {
				return nil, fmt.Errorf("tool %q output: %w", d.ID, err)
			}
		}
		*d = d.Clone()
		m.tools[d.ID] = registeredTool{
			descriptor: d,
			handler:    opts.Tools[i].Handler,
			digest:     digest,
			input:      input,
			output:     output,
		}
	}
	return m, nil
}

// BindConnectionContextProvider installs the sole native registry during setup,
// before requests are served, matching the other utility managers.
func (m *Manager) BindConnectionContextProvider(provider resourcev2.ConnectionContextProvider) {
	m.connectionProvider = provider
}

// BindHostConnections shares the process callback binding.
func (m *Manager) BindHostConnections(binding *hostconnections.Binding) { m.hostConnections = binding }

// ValidateDescriptor validates a shared action descriptor for the unary tools lane.
func ValidateDescriptor(descriptor sdkaction.Descriptor) error {
	budget := newToolCatalogBudget()
	return admitToolDescriptor(&descriptor, &budget)
}

func admitToolDescriptor(descriptor *sdkaction.Descriptor, budget *toolCatalogBudget) error {
	if err := validateToolLane(descriptor); err != nil {
		return err
	}
	size, err := sdkaction.DescriptorJSONSize(*descriptor)
	if err != nil {
		return err
	}
	return budget.add(size)
}

func validateToolLane(descriptor *sdkaction.Descriptor) error {
	if !toolIDPattern.MatchString(descriptor.ID) {
		return errors.New("tool ID must match ^[a-z0-9_]{1,64}$")
	}
	switch descriptor.Scope {
	case sdkaction.ScopePlugin, sdkaction.ScopeConnection:
	default:
		return fmt.Errorf("tool scope must be %q or %q", sdkaction.ScopePlugin, sdkaction.ScopeConnection)
	}
	if descriptor.Streaming || descriptor.Effect == sdkaction.EffectOpenUI {
		return errors.New("tools must be unary executable actions")
	}
	if descriptor.ParamsSchema == nil {
		return errors.New("tool parameters require an explicit schema")
	}
	return nil
}

func validateToolCatalogCount(count int) error {
	if count > toolspb.MaxCatalogDescriptors {
		return fmt.Errorf("tool catalog count: %w", sdkaction.ErrLimit)
	}
	return nil
}

type toolCatalogAdmission struct {
	budget toolCatalogBudget
	seen   map[string]struct{}
}

// The caller must check the count before allocating admission state.
func newToolCatalogAdmission(count int) toolCatalogAdmission {
	return toolCatalogAdmission{budget: newToolCatalogBudget(), seen: make(map[string]struct{}, count)}
}

func (a *toolCatalogAdmission) admit(d *sdkaction.Descriptor) error {
	if err := admitToolDescriptor(d, &a.budget); err != nil {
		return fmt.Errorf("tool %q: %w", d.ID, err)
	}
	if _, found := a.seen[d.ID]; found {
		return fmt.Errorf("tool %q: duplicate ID", d.ID)
	}
	a.seen[d.ID] = struct{}{}
	return nil
}

// ValidateCatalog admits unique unary tool descriptors within the tools wire limits.
func ValidateCatalog(catalog []sdkaction.Descriptor) error {
	if err := validateToolCatalogCount(len(catalog)); err != nil {
		return err
	}
	admission := newToolCatalogAdmission(len(catalog))
	for i := range catalog {
		if err := admission.admit(&catalog[i]); err != nil {
			return err
		}
	}
	return nil
}

// ListTools returns independent copies of descriptors in registration order.
func (m *Manager) ListTools(_ *types.PluginContext) ([]sdkaction.Descriptor, error) {
	out := make([]sdkaction.Descriptor, len(m.catalog))
	for i := range m.catalog {
		out[i] = m.catalog[i].Clone()
	}
	return out, nil
}

func findToolDescriptor(descriptors []sdkaction.Descriptor, id string) (*sdkaction.Descriptor, error) {
	for i := range descriptors {
		if descriptors[i].ID == id {
			return &descriptors[i], nil
		}
	}
	return nil, ErrToolNotFound
}

func validateToolCall(descriptor *sdkaction.Descriptor, digest string, input CallInput, validator *sdkaction.Validator) error {
	if input.ExpectedDescriptorDigest != digest {
		return resourcev2.NewError("RESET_REQUIRED", "Tool descriptor changed.")
	}
	// Agent-only tools honor exclusions; eligibility never grants authority.
	if !descriptor.AgentEligible() {
		return resourcev2.NewError(ErrorPermissionDenied, "Tool is not available to agents.")
	}
	var err error
	if validator != nil {
		err = validator.ValidateJSON(input.Arguments)
	} else {
		err = sdkaction.ValidateJSONValue(*descriptor.ParamsSchema, input.Arguments)
	}
	if err != nil {
		return resourcev2.NewError("INVALID_REQUEST", "Tool arguments do not match the declared schema.")
	}
	return nil
}

func validateToolRoute(scope sdkaction.Scope, ctx *types.PluginContext, route *resourcev2.AccessRoute) error {
	if scope == sdkaction.ScopePlugin {
		if route != nil || (ctx != nil && ctx.Connection != nil) {
			return resourcev2.NewError("INVALID_REQUEST", "Plugin-scoped tools require no route or selected connection.")
		}
		return nil
	}
	if route == nil || route.Connection == "" {
		return ErrConnectionRequired
	}
	if ctx != nil && ctx.Connection != nil && ctx.Connection.ID != route.Connection {
		return resourcev2.NewError("INVALID_REQUEST", "Tool route conflicts with selected connection.")
	}
	return nil
}

// CallTool dispatches only against the registered descriptor named and pinned by the call.
func (m *Manager) CallTool(ctx *types.PluginContext, input CallInput) (*Result, error) {
	tool, ok := m.tools[input.Name]
	if !ok {
		return nil, ErrToolNotFound
	}
	if err := validateToolCall(tool.descriptor, tool.digest, input, tool.input); err != nil {
		return nil, err
	}
	if err := validateToolRoute(tool.descriptor.Scope, ctx, input.Route); err != nil {
		return nil, err
	}
	if tool.descriptor.Scope == sdkaction.ScopePlugin {
		return tool.finish(ctx, input.Arguments)
	}
	if _, err := resourcev2.ToProtoAccessRoute(*input.Route); err != nil {
		return nil, err
	}
	// Metadata supplies only a selector. The lease replaces all caller profile data.
	selected := types.PluginContext{}
	if ctx != nil {
		selected = *ctx
	}
	selected.Connection = &types.Connection{ID: input.Route.Connection}
	if tool.descriptor.ConnectionOwner != "" {
		bound, err := m.hostConnections.Context(selected.Context, tool.descriptor.ConnectionOwner, *input.Route, input.DelegationToken)
		if err != nil {
			return nil, err
		}
		selected.Context = bound
		return tool.finish(&selected, input.Arguments)
	}
	var result *Result
	err := resourcev2.WithUtilityConnection(&selected, m.connectionProvider, nil, input.Route,
		func(bound *types.PluginContext) error {
			var err error
			result, err = tool.finish(bound, input.Arguments)
			return err
		})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (tool registeredTool) finish(ctx *types.PluginContext, arguments []byte) (*Result, error) {
	result, err := tool.handler(ctx, arguments)
	var classified *resourcev2.ResourceOperationError
	if errors.As(err, &classified) && classified != nil {
		switch classified.Code {
		case "GRANT_DENIED", "CONNECTION_NOT_STARTED", "OWNER_UNAVAILABLE", "DELEGATION_NOT_ACTIVE", "CONFLICT", "TIMEOUT", "UNSUPPORTED":
			return safeFailure(classified.Code), nil
		}
	}
	if errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled {
		return nil, context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded {
		return nil, context.DeadlineExceeded
	}
	if err != nil {
		code := ErrorExecutionFailed
		switch resourcev2.ErrorCode(err) {
		case ErrorUnavailable:
			code = ErrorUnavailable
		case ErrorPermissionDenied, "FORBIDDEN":
			code = ErrorPermissionDenied
		}
		switch status.Code(err) {
		case codes.Unavailable:
			code = ErrorUnavailable
		case codes.PermissionDenied:
			code = ErrorPermissionDenied
		case codes.OK, codes.Canceled, codes.Unknown, codes.InvalidArgument,
			codes.DeadlineExceeded, codes.NotFound, codes.AlreadyExists,
			codes.ResourceExhausted, codes.FailedPrecondition, codes.Aborted,
			codes.OutOfRange, codes.Unimplemented, codes.Internal, codes.DataLoss,
			codes.Unauthenticated:
			// These statuses do not change the safe execution-failure projection.
		}
		return safeFailure(code), nil
	}
	if tool.output != nil {
		return finishResult(result, tool.output.ValidateJSON), nil
	}
	return finishResult(result, nil), nil
}

// NormalizeResult validates a provider reply against its declared output schema.
// It replaces unusable success replies and explicit errors with safe results.
// Call it only when the provider returned no Go error.
func NormalizeResult(result *Result, output *sdkaction.Schema) *Result {
	if output == nil {
		return finishResult(result, nil)
	}
	return finishResult(result, func(raw []byte) error {
		return sdkaction.ValidateJSONValue(*output, raw)
	})
}

func finishResult(result *Result, validate func([]byte) error) *Result {
	if result == nil {
		return safeFailure(ErrorOutcomeUnknown)
	}
	if result.IsError {
		return safeFailure(result.ErrorCode)
	}
	raw := result.StructuredContent
	if validate != nil {
		if err := validate(raw); err != nil {
			return safeFailure(ErrorOutcomeUnknown)
		}
	} else if len(raw) != 0 {
		// Without a declaration, enforce the JSON object wire contract, not a schema.
		if sdkaction.ValidateJSON(raw) != nil || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			return safeFailure(ErrorOutcomeUnknown)
		}
	}
	for _, content := range result.Content {
		if !utf8.ValidString(content.Text) {
			return safeFailure(ErrorOutcomeUnknown)
		}
	}
	return result
}
