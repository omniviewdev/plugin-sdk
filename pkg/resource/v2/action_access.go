package resourcev2

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"unicode/utf8"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

const (
	// MaxActionAccessBytes bounds the JSON of an access request and of its answers.
	MaxActionAccessBytes = 16 << 10
	// MaxActionAccessActions bounds the action IDs of one access request.
	MaxActionAccessActions = 32
	// MaxActionAccessReasonBytes bounds the reason of one answer.
	MaxActionAccessReasonBytes = 200
)

// AccessState is a provider's answer about one action for the person's own credential.
type AccessState string

const (
	// AccessAllowed says the credential allows what the action will do.
	AccessAllowed AccessState = "allowed"
	// AccessDenied says it does not. The answer carries a reason.
	AccessDenied AccessState = "denied"
	// AccessUnknown says the provider cannot tell. A host runs on: the provider's own
	// check at write time is the authority.
	AccessUnknown AccessState = "unknown"
)

// ActionAccessor is optional, beside ActionCatalog. It answers, for the credential
// of the route's connection, whether an action may be done, for the descriptors that
// declare sdkaction.Availability.Provider. It is a read: it changes nothing, and an
// answer can only narrow what a host offers. Calls may run concurrently; honor
// cancellation and keep reasons public-safe, as for Actioner.
type ActionAccessor interface {
	ActionAccess(ctx context.Context, request ActionAccessRequest) ([]ActionAccess, error)
}

// ActionAccessRequest asks about up to MaxActionAccessActions actions of one target.
// Its target members follow ActionRequest: an instance action names a Reference, a
// type action a TypeTarget, and a connection action only its Route. A plugin action
// has no provider arm.
type ActionAccessRequest struct {
	Route      AccessRoute
	Reference  ResourceReference // zero for a type or connection action
	TypeTarget *TypeActionTarget
	Actions    []string
}

// Scope is the scope the request targets, as ActionRequest.Scope tells it.
func (r ActionAccessRequest) Scope() sdkaction.Scope {
	return ActionRequest{Route: r.Route, Reference: r.Reference, TypeTarget: r.TypeTarget}.Scope()
}

// ActionAccess is the answer for one action.
type ActionAccess struct {
	Action string      `json:"action"`
	State  AccessState `json:"state"`
	// Reason is up to MaxActionAccessReasonBytes, and required for a denied answer.
	Reason string `json:"reason,omitempty"`
}

// ValidateActionAccessRequest admits a request: a route, exactly one target of an
// instance, type or connection action, and 1 to MaxActionAccessActions distinct IDs.
func ValidateActionAccessRequest(r ActionAccessRequest) error {
	if err := admission(r); err != nil {
		return err
	}
	if err := validateRoute(r.Route); err != nil {
		return err
	}
	if r.TypeTarget != nil && !zeroReference(r.Reference) {
		return invalid("action access allows at most one target")
	}
	if err := ValidateActionRequest(ActionRequest{
		Route: r.Route, Reference: r.Reference, TypeTarget: r.TypeTarget, Action: "access",
		Input: Value{Kind: valueKindNull},
	}); err != nil {
		return err
	}
	if len(r.Actions) == 0 || len(r.Actions) > MaxActionAccessActions {
		return invalid("action access requires one to thirty-two actions")
	}
	for i, id := range r.Actions {
		if err := text(id, true); err != nil {
			return err
		}
		if slices.Contains(r.Actions[:i], id) {
			return invalid("action access names an action twice")
		}
	}
	return nil
}

// ValidateActionAccess admits one answer.
func ValidateActionAccess(a ActionAccess) error {
	if err := text(a.Action, true); err != nil {
		return err
	}
	if len(a.Reason) > MaxActionAccessReasonBytes || !utf8.ValidString(a.Reason) {
		return invalid("invalid action access reason")
	}
	switch a.State {
	case AccessAllowed, AccessUnknown:
	case AccessDenied:
		if a.Reason == "" {
			return invalid("a denied action access requires a reason")
		}
	default:
		return invalid("unknown action access state")
	}
	return nil
}

// ValidateActionAccessAnswers admits the answers to a request: every answer is valid,
// names an action of the request, and names it once.
func ValidateActionAccessAnswers(request ActionAccessRequest, answers []ActionAccess) error {
	for i := range answers {
		if err := ValidateActionAccess(answers[i]); err != nil {
			return err
		}
		if !slices.Contains(request.Actions, answers[i].Action) {
			return invalid("action access answers an action the request did not name")
		}
		for j := range i {
			if answers[j].Action == answers[i].Action {
				return invalid("action access answers an action twice")
			}
		}
	}
	return nil
}

// actionAccessRequestWire is the request body: the route travels beside it, in the
// route of the ancillary request that fences the catalog.
type actionAccessRequestWire struct {
	Reference  *ResourceReference `json:"reference,omitempty"`
	TypeTarget *TypeActionTarget  `json:"typeTarget,omitempty"`
	Actions    []string           `json:"actions"`
}

// EncodeActionAccessRequest returns the bounded JSON body of a request, without its route.
func EncodeActionAccessRequest(r ActionAccessRequest) ([]byte, error) {
	if err := ValidateActionAccessRequest(r); err != nil {
		return nil, err
	}
	wire := actionAccessRequestWire{TypeTarget: r.TypeTarget, Actions: r.Actions}
	if !zeroReference(r.Reference) {
		wire.Reference = &r.Reference
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return nil, invalid("invalid action access request")
	}
	if len(raw) > MaxActionAccessBytes {
		return nil, limited("action access request exceeds limit")
	}
	return raw, nil
}

// DecodeActionAccessRequest strictly reads a request body and admits it with route.
func DecodeActionAccessRequest(route AccessRoute, raw []byte) (ActionAccessRequest, error) {
	var wire actionAccessRequestWire
	if err := decodeActionAccessJSON(raw, &wire); err != nil {
		return ActionAccessRequest{}, err
	}
	request := ActionAccessRequest{Route: route, TypeTarget: wire.TypeTarget, Actions: wire.Actions}
	if wire.Reference != nil {
		request.Reference = *wire.Reference
	}
	if err := ValidateActionAccessRequest(request); err != nil {
		return ActionAccessRequest{}, err
	}
	return request, nil
}

// EncodeActionAccessAnswers returns the bounded JSON array of answers to request.
func EncodeActionAccessAnswers(request ActionAccessRequest, answers []ActionAccess) ([]byte, error) {
	if err := ValidateActionAccessAnswers(request, answers); err != nil {
		return nil, err
	}
	if answers == nil {
		answers = []ActionAccess{}
	}
	raw, err := json.Marshal(answers)
	if err != nil {
		return nil, invalid("invalid action access answers")
	}
	if len(raw) > MaxActionAccessBytes {
		return nil, limited("action access answers exceed limit")
	}
	return raw, nil
}

// DecodeActionAccessAnswers strictly reads the JSON array of answers to request.
func DecodeActionAccessAnswers(request ActionAccessRequest, raw []byte) ([]ActionAccess, error) {
	var answers []ActionAccess
	if err := decodeActionAccessJSON(raw, &answers); err != nil {
		return nil, err
	}
	if answers == nil {
		return nil, invalid("action access answers must be an array")
	}
	if err := ValidateActionAccessAnswers(request, answers); err != nil {
		return nil, err
	}
	return answers, nil
}

// decodeActionAccessJSON reads exactly one bounded JSON document into out, refusing
// unknown members and duplicate keys.
func decodeActionAccessJSON(raw []byte, out any) error {
	if len(raw) == 0 {
		return invalid("empty action access document")
	}
	if len(raw) > MaxActionAccessBytes {
		return limited("action access document exceeds limit")
	}
	if err := ValidateJSON(raw); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return invalid("invalid action access document")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return invalid("invalid action access document")
	}
	return nil
}

// ResolveActionAccessDescriptors returns, in the order of request.Actions, the
// descriptors of the actions a provider may be asked about: each declared for the
// request's target in the provider's catalog, of the target's scope, and declaring
// Availability.Provider. Any other action is refused as a whole, so a provider is
// never asked about an action that did not opt in.
func ResolveActionAccessDescriptors(
	ctx context.Context, catalog ActionCatalog, request ActionAccessRequest,
) ([]sdkaction.Descriptor, error) {
	if err := ValidateActionAccessRequest(request); err != nil {
		return nil, err
	}
	scope := request.Scope()
	typ := ""
	switch scope { //nolint:exhaustive // A connection request names no type, and a plugin request is refused above.
	case sdkaction.ScopeInstance:
		typ = request.Reference.Address.Type
	case sdkaction.ScopeType:
		typ = request.TypeTarget.Type
	}
	descriptors, err := catalog.GetActions(ctx, request.Route, typ)
	if err != nil {
		return nil, err
	}
	catalogScope := scope
	if scope == sdkaction.ScopeInstance {
		catalogScope = sdkaction.ScopeType
	}
	if err = validateResourceActionCatalog(descriptors, catalogScope); err != nil {
		return nil, err
	}
	out := make([]sdkaction.Descriptor, 0, len(request.Actions))
	for _, id := range request.Actions {
		index := slices.IndexFunc(descriptors, func(d sdkaction.Descriptor) bool {
			return d.ID == id && d.Scope == scope
		})
		if index < 0 {
			return nil, NewError(errorCodeUnsupported, "Action is not advertised.")
		}
		if descriptors[index].Availability == nil || descriptors[index].Availability.Provider == nil {
			return nil, NewError(errorCodeUnsupported, "Action does not declare provider access.")
		}
		out = append(out, descriptors[index].Clone())
	}
	return out, nil
}
