package action

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxDescriptorBytes = 32 << 20
	maxDescriptorNodes = 262144

	maxGroupBytes               = 64
	maxConfirmationTitleBytes   = 120
	maxConfirmationMessageBytes = 1024
	maxConfirmationLabelBytes   = 40
	maxAvailabilityReasonBytes  = 200
	maxAvailabilityConditions   = 8
	maxProviderOperations       = 8
	maxProviderOperationBytes   = 128
	maxConditionFieldKeys       = 8
	maxConditionKeyBytes        = 128
	maxFollowTypeBytes          = 256
	maxFollowDimensionBytes     = 128
	maxReversedByBytes          = 256

	decimalBase = 10
)

// Validate admits a descriptor, including its schemas and authoring rules.
// ErrLimit distinguishes budget failures from malformed declarations.
// It is what a host runs on a descriptor a plugin sent, so it keeps the limits of
// SDK v0.58.0 for the members that existed then (the label, the description, an
// agent action's description) and holds the keywords to their rules. A plugin
// declaring an action runs [ValidateAuthored], which adds the newer limits.
func Validate(d Descriptor) error {
	_, err := inspectDescriptor(&d)
	return err
}

// DescriptorJSONSize validates d and reports the length of its compact
// json.Marshal encoding without serializing it.
func DescriptorJSONSize(d Descriptor) (int, error) {
	size, err := inspectDescriptor(&d)
	return size.bytes, err
}

// offeredToAgents reports whether a host offers an action to agents at all: a finite one that is eligible, and on a
// connection or for the plugin only with an explicit Presentation.Agent.
func offeredToAgents(d Descriptor) bool {
	if d.Streaming || !d.AgentEligible() {
		return false
	}
	asked := d.Presentation != nil && d.Presentation.Agent != nil
	return asked || d.Scope != ScopeConnection && d.Scope != ScopePlugin
}

// ValidateCatalog admits a catalog of uniquely named descriptors without
// changing its order or contents.
func ValidateCatalog(catalog []Descriptor) error {
	var bytes int
	for i := range catalog {
		size, err := inspectDescriptor(&catalog[i])
		if err != nil {
			return err
		}
		if size.bytes > maxDescriptorBytes-bytes {
			return limitError("action catalog byte limit")
		}
		bytes += size.bytes
	}
	if len(catalog) < 2 {
		return nil
	}
	seen := make(map[string]struct{}, len(catalog))
	for i := range catalog {
		id := catalog[i].ID
		if _, exists := seen[id]; exists {
			return errors.New("duplicate action descriptor")
		}
		seen[id] = struct{}{}
	}
	return nil
}

// actionFootprint counts compact JSON before allocating an encoding. An
// object's member names contribute bytes but not value nodes.
type actionFootprint struct {
	bytes int
	nodes int
}

func actionContainer() actionFootprint { return actionFootprint{bytes: 2, nodes: 1} }

func (s *actionFootprint) element(value actionFootprint) {
	if s.nodes > 1 {
		s.bytes++ // Comma between values.
	}
	s.bytes += value.bytes
	s.nodes += value.nodes
}

func (s *actionFootprint) member(name string, value actionFootprint) {
	value.bytes += len(name) + 3 // Quotes and colon; field names are fixed ASCII.
	s.element(value)
}

func actionAtom(bytes int) actionFootprint { return actionFootprint{bytes: bytes, nodes: 1} }
func actionText(s string) actionFootprint  { return actionAtom(quotedJSONSize(s)) }

func actionBool(b bool) actionFootprint {
	if b {
		return actionAtom(len("true"))
	}
	return actionAtom(len("false"))
}

func inspectDescriptor(d *Descriptor) (actionFootprint, error) {
	if d.ID == "" {
		return actionFootprint{}, errors.New("action ID is required")
	}
	switch d.Scope {
	case ScopeInstance, ScopeType, ScopeConnection, ScopePlugin:
	default:
		return actionFootprint{}, errors.New("unknown action scope")
	}
	switch d.Effect {
	case EffectRead, EffectWrite, EffectDestructive, EffectOpenUI:
	default:
		return actionFootprint{}, errors.New("action requires a known effect")
	}
	if d.Effect == EffectOpenUI && (d.Streaming || d.Cancellation != "") {
		return actionFootprint{}, errors.New("open-ui action cannot stream or declare cancellation")
	}
	if d.Bulk && d.Scope != ScopeInstance {
		return actionFootprint{}, errors.New("bulk action requires instance scope")
	}
	if d.ConnectionOwner != "" && d.Scope != ScopeConnection {
		return actionFootprint{}, errors.New("action connection owner requires connection scope")
	}
	// An access request carries no delegation token, so the plugin could only answer for the
	// credential of the route, not the owner's. Combining them waits for a decision.
	if d.ConnectionOwner != "" && d.Availability != nil && d.Availability.Provider != nil {
		return actionFootprint{}, errors.New("action provider availability cannot be combined with a connection owner")
	}
	if d.FormState != "" && (d.ParamsSchema == nil || d.FormState == d.ID) {
		return actionFootprint{}, errors.New("action form state requires a params schema and another action")
	}
	if err := validateReversedBy(d); err != nil {
		return actionFootprint{}, err
	}
	if err := validateFormPaths(d); err != nil {
		return actionFootprint{}, err
	}
	if d.ProgressSchema != nil && !d.Streaming {
		return actionFootprint{}, errors.New("action progress schema requires streaming")
	}
	switch d.Cancellation {
	case "", CancellationStop:
	case CancellationDetach:
		if !d.Streaming {
			return actionFootprint{}, errors.New("detach cancellation requires streaming")
		}
	default:
		return actionFootprint{}, errors.New("unknown action cancellation")
	}
	switch d.Preview {
	case "":
	case PreviewDryRun:
		if d.Streaming {
			return actionFootprint{}, errors.New("streaming action cannot declare a preview")
		}
		if d.Effect == EffectRead || d.Effect == EffectOpenUI {
			return actionFootprint{}, errors.New("read and open-ui actions have nothing to preview")
		}
	default:
		return actionFootprint{}, errors.New("unknown action preview")
	}
	if err := validateFollows(d); err != nil {
		return actionFootprint{}, err
	}
	if d.DeadlineSeconds > MaxDeadlineSeconds {
		return actionFootprint{}, errors.New("action deadline exceeds limit")
	}
	if err := validateKeybinding(d.Keybinding); err != nil {
		return actionFootprint{}, err
	}
	if err := validateGroup(d.Group); err != nil {
		return actionFootprint{}, err
	}

	size := actionContainer()
	for _, field := range [...]struct{ name, value string }{
		{"id", d.ID}, {"label", d.Label}, {"description", d.Description}, {"icon", d.Icon}, {"connectionOwner", d.ConnectionOwner},
		{"formState", d.FormState}, {"reversedBy", d.ReversedBy},
	} {
		if (field.name == "connectionOwner" || field.name == "formState" || field.name == "reversedBy") && field.value == "" {
			continue
		}
		if len(field.value) > maxDescriptorBytes-size.bytes {
			return actionFootprint{}, limitError("action descriptor byte limit")
		}
		if !utf8.ValidString(field.value) {
			return actionFootprint{}, errors.New("invalid UTF-8 in action descriptor")
		}
		size.member(field.name, actionText(field.value))
	}
	if err := ValidateKeywords(d.Keywords); err != nil {
		return actionFootprint{}, err
	}
	if len(d.Keywords) != 0 {
		keywords := actionContainer()
		for _, word := range d.Keywords {
			keywords.element(actionText(word))
		}
		size.member("keywords", keywords)
	}
	size.member("scope", actionText(string(d.Scope)))
	size.member("streaming", actionBool(d.Streaming))
	size.member("effect", actionText(string(d.Effect)))
	for _, field := range [...]struct {
		name   string
		schema *Schema
	}{
		{"paramsSchema", d.ParamsSchema}, {"outputSchema", d.OutputSchema}, {"progressSchema", d.ProgressSchema},
	} {
		if field.schema != nil {
			budget, err := inspectSchema(*field.schema)
			if err != nil {
				return actionFootprint{}, fmt.Errorf("action %s: %w", field.name, err)
			}
			size.member(field.name, actionFootprint{bytes: budget.bytes, nodes: budget.nodes})
		}
	}
	if err := inspectDescriptorMetadata(d, &size); err != nil {
		return actionFootprint{}, err
	}
	if size.bytes > maxDescriptorBytes || size.nodes > maxDescriptorNodes {
		return actionFootprint{}, limitError("action descriptor JSON limit")
	}
	return size, nil
}

func inspectDescriptorMetadata(d *Descriptor, size *actionFootprint) error {
	c := d.Confirmation
	if c != nil {
		confirmation, err := inspectConfirmation(c, d.Scope == ScopeInstance || d.Accepts != nil)
		if err != nil {
			return err
		}
		size.member("confirmation", confirmation)
	}
	if d.Follows != nil {
		size.member("follows", followsFootprint(d.Follows))
	}
	if d.Accepts != nil {
		if err := validateAccepts(d); err != nil {
			return err
		}
		accepts, types := actionContainer(), actionContainer()
		for _, typ := range d.Accepts.Types {
			types.element(actionText(typ))
		}
		accepts.member("types", types)
		accepts.member("selection", actionText(string(d.Accepts.Selection)))
		size.member("accepts", accepts)
	}
	if d.Effect == EffectDestructive && (c == nil || strings.TrimSpace(c.Title) == "" ||
		strings.TrimSpace(c.Message) == "" || strings.TrimSpace(c.Label) == "") {
		return errors.New("destructive action requires confirmation title, message and label")
	}
	if d.Availability != nil {
		availability, err := inspectAvailability(d.Availability, d.Scope)
		if err != nil {
			return err
		}
		size.member("availability", availability)
	}
	if d.Presentation != nil {
		p := actionContainer()
		if d.Presentation.Primary {
			p.member("primary", actionBool(true))
		}
		if d.Presentation.Palette != nil {
			p.member("palette", actionBool(*d.Presentation.Palette))
		}
		if d.Presentation.Agent != nil {
			p.member("agent", actionBool(*d.Presentation.Agent))
		}
		if d.Presentation.AgentOnly {
			if !offeredToAgents(*d) {
				return errors.New("agent-only action is offered to no agent")
			}
			p.member("agentOnly", actionBool(true))
		}
		size.member("presentation", p)
	}
	for _, flag := range [...]struct {
		name  string
		value bool
	}{
		{"hidden", d.Hidden}, {"idempotent", d.Idempotent}, {"openWorld", d.OpenWorld}, {"bulk", d.Bulk},
	} {
		if flag.value {
			size.member(flag.name, actionBool(true))
		}
	}
	for _, field := range [...]struct{ name, value string }{
		{"group", d.Group}, {"cancellation", string(d.Cancellation)}, {"keybinding", d.Keybinding},
		{"preview", string(d.Preview)},
	} {
		if field.value != "" {
			size.member(field.name, actionText(field.value))
		}
	}
	var integer [12]byte
	if d.Order != 0 {
		size.member("order", actionAtom(len(strconv.AppendInt(integer[:0], int64(d.Order), 10))))
	}
	if d.DeadlineSeconds != 0 {
		size.member("deadlineSeconds", actionAtom(len(strconv.AppendUint(integer[:0], uint64(d.DeadlineSeconds), 10))))
	}
	if d.MinIntervalMs != 0 {
		size.member("minIntervalMs", actionAtom(len(strconv.AppendUint(integer[:0], uint64(d.MinIntervalMs), decimalBase))))
	}
	return nil
}

// validateReversedBy admits what one descriptor alone can say of its opposite: the id of another action, visible text,
// on a write. That the other action is one, and of what kind, is a rule of declarations (see resource/v2).
func validateReversedBy(d *Descriptor) error {
	id := d.ReversedBy
	switch {
	case id == "":
		return nil
	case d.Effect != EffectWrite && d.Effect != EffectDestructive:
		return errors.New("only a write is reversed by an action")
	case id == d.ID:
		return errors.New("an action is not reversed by itself")
	case !validActionText(id, 1, maxReversedByBytes) ||
		strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return errors.New("invalid reversed-by action ID")
	}
	return nil
}

// validateFollows admits a follow declaration with the interval that goes with it. An interval with no
// declaration is refused: nothing would run on it, and its author may take it for a polling period.
func validateFollows(d *Descriptor) error {
	f := d.Follows
	if f == nil {
		if d.MinIntervalMs != 0 {
			return errors.New("action minimum interval requires follows")
		}
		return nil
	}
	switch {
	case d.Effect != EffectRead:
		return errors.New("follows requires a read action")
	case d.Streaming:
		return errors.New("follows requires a finite action")
	case d.Confirmation != nil:
		return errors.New("follows requires an action without confirmation")
	case d.MinIntervalMs != 0 && (d.MinIntervalMs < MinIntervalFloorMs || d.MinIntervalMs > MinIntervalCeilingMs):
		return errors.New("action minimum interval out of range")
	case !f.Self && f.Types == nil:
		return errors.New("follows declares nothing to follow")
	case f.Self && d.Scope != ScopeInstance:
		return errors.New("follows self requires instance scope")
	}
	return validateFollowTypes(d.Scope, f)
}

// validateFollowTypes admits the types of a declaration, with the Where and Dimension that belong to them.
func validateFollowTypes(scope Scope, f *Follows) error {
	if len(f.Types) == 0 {
		switch {
		case f.Types != nil:
			return errors.New("follows types must not be empty")
		case f.Where != "":
			return errors.New("follows where requires types")
		case f.Dimension != "":
			return errors.New("follows dimension requires where named")
		}
		return nil
	}
	if len(f.Types) > MaxFollowTypes {
		return errors.New("follows names too many types")
	}
	if scope == ScopePlugin {
		return errors.New("follows types requires an action with a connection")
	}
	for i, typ := range f.Types {
		if !validActionText(typ, 1, maxFollowTypeBytes) {
			return errors.New("invalid follows type")
		}
		if slices.Contains(f.Types[:i], typ) {
			return errors.New("follows names a type twice")
		}
	}
	return validateFollowWhere(scope, f)
}

func validateFollowWhere(scope Scope, f *Follows) error {
	switch f.Where {
	case FollowEverywhere:
	case FollowTarget:
		if scope != ScopeInstance && scope != ScopeType {
			return errors.New("follows where target requires instance or type scope")
		}
	case FollowNamed:
		if scope != ScopeInstance {
			return errors.New("follows where named requires instance scope")
		}
		if f.Dimension == "" {
			return errors.New("follows where named requires a dimension")
		}
		if !validActionText(f.Dimension, 1, maxFollowDimensionBytes) {
			return errors.New("invalid follows dimension")
		}
		return nil
	case "":
		return errors.New("follows types require where")
	default:
		return errors.New("unknown follows where")
	}
	if f.Dimension != "" {
		return errors.New("follows dimension requires where named")
	}
	return nil
}

// followsFootprint counts the compact JSON of an admitted declaration.
func followsFootprint(f *Follows) actionFootprint {
	size := actionContainer()
	if f.Self {
		size.member("self", actionBool(true))
	}
	if len(f.Types) != 0 {
		types := actionContainer()
		for _, typ := range f.Types {
			types.element(actionText(typ))
		}
		size.member("types", types)
	}
	for _, field := range [...]struct{ name, value string }{
		{"where", string(f.Where)}, {"dimension", f.Dimension},
	} {
		if field.value != "" {
			size.member(field.name, actionText(field.value))
		}
	}
	return size
}

func validateGroup(group string) error {
	if len(group) > maxGroupBytes {
		return errors.New("action group too long")
	}
	for i := range len(group) {
		c := group[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return errors.New("action group must use lowercase letters, digits or hyphens")
		}
	}
	return nil
}

func validActionText(s string, minBytes, maxBytes int) bool {
	return len(s) >= minBytes && len(s) <= maxBytes && utf8.ValidString(s)
}

func inspectConfirmation(c *Confirmation, named bool) (actionFootprint, error) {
	if !validActionText(c.Title, 1, maxConfirmationTitleBytes) {
		return actionFootprint{}, errors.New("invalid action confirmation title")
	}
	if !validActionText(c.Message, 0, maxConfirmationMessageBytes) {
		return actionFootprint{}, errors.New("invalid action confirmation message")
	}
	if !validActionText(c.Label, 1, maxConfirmationLabelBytes) {
		return actionFootprint{}, errors.New("invalid action confirmation label")
	}
	if !named && (strings.Contains(c.Title, "{name}") || strings.Contains(c.Message, "{name}")) {
		return actionFootprint{}, errors.New("action confirmation names a target the scope does not have")
	}
	size := actionContainer()
	size.member("title", actionText(c.Title))
	if c.Message != "" {
		size.member("message", actionText(c.Message))
	}
	size.member("label", actionText(c.Label))
	return size, nil
}

func inspectAvailability(a *Availability, scope Scope) (actionFootprint, error) {
	if len(a.Representation) > maxDescriptorBytes {
		return actionFootprint{}, limitError("action availability byte limit")
	}
	if !validActionText(a.Reason, 1, maxAvailabilityReasonBytes) {
		return actionFootprint{}, errors.New("invalid action availability reason")
	}
	size := actionContainer()
	size.member("reason", actionText(a.Reason))
	if a.Provider != nil {
		provider, err := inspectProviderArm(a, scope)
		if err != nil {
			return actionFootprint{}, err
		}
		size.member("provider", provider)
		if len(a.When) == 0 {
			return size, nil
		}
	}
	return inspectConditions(a, scope, size)
}

// inspectProviderArm admits the provider arm of an availability: an instance, type or connection action, and no
// representation without conditions to name it for.
func inspectProviderArm(a *Availability, scope Scope) (actionFootprint, error) {
	if scope != ScopeInstance && scope != ScopeType && scope != ScopeConnection {
		return actionFootprint{}, errors.New("action provider availability requires instance, type or connection scope")
	}
	if len(a.When) == 0 && a.Representation != "" {
		return actionFootprint{}, errors.New("action availability representation requires conditions")
	}
	return inspectProviderAccess(a.Provider)
}

// inspectConditions admits the conditions of an availability over the displayed record, and adds them to size.
func inspectConditions(a *Availability, scope Scope, size actionFootprint) (actionFootprint, error) {
	if a.Representation == "" || !utf8.ValidString(a.Representation) {
		return actionFootprint{}, errors.New("invalid action availability representation")
	}
	if len(a.When) == 0 || len(a.When) > maxAvailabilityConditions {
		return actionFootprint{}, errors.New("action availability conditions out of range")
	}
	if scope != ScopeInstance {
		return actionFootprint{}, errors.New("action availability requires instance scope")
	}
	size.member("representation", actionText(a.Representation))
	when := actionContainer()
	for i := range a.When {
		condition, err := inspectCondition(&a.When[i])
		if err != nil {
			return actionFootprint{}, err
		}
		when.element(condition)
		if when.bytes > maxDescriptorBytes-size.bytes {
			return actionFootprint{}, limitError("action availability byte limit")
		}
	}
	size.member("when", when)
	return size, nil
}

func inspectProviderAccess(p *ProviderAccess) (actionFootprint, error) {
	if len(p.Operations) == 0 || len(p.Operations) > maxProviderOperations {
		return actionFootprint{}, errors.New("action provider availability requires one to eight operations")
	}
	operations := actionContainer()
	for _, operation := range p.Operations {
		if !validActionText(operation, 1, maxProviderOperationBytes) {
			return actionFootprint{}, errors.New("invalid action provider availability operation")
		}
		operations.element(actionText(operation))
	}
	size := actionContainer()
	size.member("operations", operations)
	return size, nil
}

func inspectCondition(c *Condition) (actionFootprint, error) {
	if len(c.Field) == 0 || len(c.Field) > maxConditionFieldKeys {
		return actionFootprint{}, errors.New("action availability condition field out of range")
	}
	path := actionContainer()
	for _, key := range c.Field {
		if !validActionText(key, 1, maxConditionKeyBytes) {
			return actionFootprint{}, errors.New("invalid action availability condition key")
		}
		path.element(actionText(key))
	}
	size := actionContainer()
	size.member("field", path)
	switch c.Op {
	case ConditionEquals, ConditionNotEquals:
		if c.Value == nil {
			return actionFootprint{}, errors.New("action availability condition requires a value")
		}
		if c.Value.Kind == scalarTimestamp {
			return actionFootprint{}, errors.New("action availability condition does not accept timestamps")
		}
		value, err := inspectScalar(c.Value)
		if err != nil {
			return actionFootprint{}, err
		}
		size.member("value", value.size)
	case ConditionPresent, ConditionAbsent:
		if c.Value != nil {
			return actionFootprint{}, errors.New("action availability condition takes no value")
		}
	default:
		return actionFootprint{}, errors.New("unknown action availability condition operator")
	}
	size.member("op", actionText(c.Op))
	return size, nil
}
