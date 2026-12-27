package resourcev2

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// The bounds of an action's plan. A plan over one is refused, never cut: a person says yes to all of it or to none.
const (
	// MaxChosen is the most objects a person chooses for one action.
	MaxChosen = 64
	// MaxPlanTargets is the most objects one plan writes.
	MaxPlanTargets = 64
	// MaxPlanChanges is the most changes of all the targets of one plan, and MaxTargetChanges of one target.
	MaxPlanChanges   = 64
	MaxTargetChanges = 16
	// MaxPlanPathBytes is the longest path of a change, and MaxPlanValueBytes the longest encoded value: a person
	// reads both.
	MaxPlanPathBytes  = 256
	MaxPlanValueBytes = 1 << 10
	// MaxPlanBytes is the most a whole plan takes encoded.
	MaxPlanBytes = 32 << 10
)

// PlanOp is what a PlanChange does to the value at its path.
type PlanOp string

const (
	// PlanAdd gives a path a value it did not have, and makes the maps on the way that are missing.
	PlanAdd PlanOp = "add"
	// PlanReplace gives a path another value.
	PlanReplace PlanOp = "replace"
	// PlanRemove takes the value of a path away. It has no value.
	PlanRemove PlanOp = "remove"
)

// PlanChange is one change of a field of an object. It is data and not text: the host writes the question's line from
// it, and writes exactly it. Path is a JSON Pointer (RFC 6901) into the object's body, through maps only: a list is
// replaced whole.
type PlanChange struct {
	Path  string `json:"path"`
	Op    PlanOp `json:"op"`
	Value *Value `json:"value,omitempty"`
}

// PlanTarget is one object a plan writes: its address and incarnation, the revision the planner read it at, and what
// changes.
type PlanTarget struct {
	Reference ResourceReference `json:"reference"`
	Revision  string            `json:"revision"`
	Changes   []PlanChange      `json:"changes"`
}

// PlanSkip is a chosen object that the plan leaves as it is, with one line why.
type PlanSkip struct {
	Reference ResourceReference `json:"reference"`
	Reason    string            `json:"reason"`
}

// ActionPlan is what a plugin answers when it is asked what an action that accepts chosen objects would change. The
// host shows it to the person, and on a yes writes the changes of the targets in their order. No target and no blocker
// says there is nothing to change. A blocker says why the action cannot run, and nothing is offered. Warnings and
// blockers are bounded as a preview's are.
type ActionPlan struct {
	Targets  []PlanTarget `json:"targets"`
	Skipped  []PlanSkip   `json:"skipped"`
	Warnings []string     `json:"warnings"`
	Blockers []string     `json:"blockers"`
}

// ValidateActionPlan admits a plan: its bounds, each object once, each change well formed.
func ValidateActionPlan(p ActionPlan) error {
	if err := admission(p); err != nil {
		return err
	}
	if len(p.Targets) > MaxPlanTargets || len(p.Skipped) > MaxChosen {
		return limited("plan object count")
	}
	if err := (sdkaction.Preview{Warnings: p.Warnings, Blockers: p.Blockers}).Validate(); err != nil {
		return invalid("plan warnings and blockers are lines of plain text, at most 8 of each")
	}
	objects := objectsOnce{}
	if err := validatePlanTargets(p.Targets, objects); err != nil {
		return err
	}
	for i := range p.Skipped {
		if err := objects.add(p.Skipped[i].Reference); err != nil {
			return err
		}
		if !planLine(p.Skipped[i].Reason, sdkaction.MaxPreviewTextBytes) {
			return invalid("a skipped object has one line of plain text why")
		}
	}
	return nil
}

// objectsOnce is the objects a list names so far: each is named with its incarnation, and once.
type objectsOnce map[string]bool

func (o objectsOnce) add(r ResourceReference) error {
	if r.Incarnation == nil {
		return invalid("an object is named with its incarnation")
	}
	if err := validateReference(r); err != nil {
		return err
	}
	key, err := AddressKey(r.Address)
	if err != nil {
		return err
	}
	if o[key] {
		return invalid("each object is named once")
	}
	o[key] = true
	return nil
}

func validatePlanTargets(targets []PlanTarget, objects objectsOnce) error {
	changes := 0
	for i := range targets {
		target := &targets[i]
		if err := objects.add(target.Reference); err != nil {
			return err
		}
		if err := sdkaction.ValidRevision(target.Revision); err != nil {
			return invalid("a plan target needs the revision it was read at")
		}
		changes += len(target.Changes)
		if len(target.Changes) == 0 || len(target.Changes) > MaxTargetChanges || changes > MaxPlanChanges {
			return limited("a plan target has 1 to 16 changes, and a plan at most 64")
		}
		if err := validatePlanChanges(target.Changes); err != nil {
			return err
		}
	}
	return nil
}

func validatePlanChanges(changes []PlanChange) error {
	for i := range changes {
		change := &changes[i]
		if !planPath(change.Path) {
			return invalid("a plan path is a JSON Pointer to a field, of at most 256 bytes")
		}
		// Two changes of which one holds the other would say one thing and write another.
		for _, other := range changes[:i] {
			if within(change.Path, other.Path) || within(other.Path, change.Path) {
				return invalid("the paths of one target do not overlap")
			}
		}
		if err := validatePlanValue(change.Op, change.Value); err != nil {
			return err
		}
	}
	return nil
}

func validatePlanValue(op PlanOp, value *Value) error {
	switch {
	case op == PlanRemove && value == nil:
		return nil
	case op == PlanRemove:
		return invalid("a plan remove has no value")
	case op != PlanAdd && op != PlanReplace:
		return invalid("unknown plan change operation")
	case value == nil:
		return invalid("a plan add or replace has a value")
	}
	if err := ValidateValue(*value); err != nil {
		return err
	}
	if proto.Size(toValue(*value)) > MaxPlanValueBytes {
		return limited("plan value byte limit")
	}
	return nil
}

// planPath admits a JSON Pointer that names a member: it starts with a slash, and ~ stands only as ~0 or ~1.
func planPath(path string) bool {
	if len(path) < 2 || path[0] != '/' || !planLine(path, MaxPlanPathBytes) {
		return false
	}
	for i := range len(path) {
		if path[i] == '~' && (i+1 == len(path) || path[i+1] != '0' && path[i+1] != '1') {
			return false
		}
	}
	return true
}

// within reports whether path is at outer or below it.
func within(path, outer string) bool {
	return path == outer || strings.HasPrefix(path, outer+"/")
}

func planLine(text string, most int) bool {
	return text != "" && len(text) <= most && utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl)
}

// validateEncodedPlan holds the encoded plan to its bound.
func validateEncodedPlan(p *resourcepb.ActionPlan) error {
	if proto.Size(p) > MaxPlanBytes {
		return limited("plan byte limit")
	}
	return nil
}

// ToProtoActionPlan validates a plan and encodes it.
func ToProtoActionPlan(v ActionPlan) (*resourcepb.ActionPlan, error) {
	p, err := toProto(v, ValidateActionPlan, toActionPlan)
	if err != nil {
		return nil, err
	}
	if err = validateEncodedPlan(p); err != nil {
		return nil, err
	}
	return p, nil
}

// FromProtoActionPlan decodes and validates a plan.
func FromProtoActionPlan(p *resourcepb.ActionPlan) (ActionPlan, error) {
	if p != nil {
		if err := validateEncodedPlan(p); err != nil {
			return ActionPlan{}, err
		}
	}
	return fromProto(p, (*adapterDecoder).actionPlan, ValidateActionPlan)
}

func toActionPlan(v ActionPlan) *resourcepb.ActionPlan {
	p := &resourcepb.ActionPlan{Warnings: v.Warnings, Blockers: v.Blockers}
	for i := range v.Targets {
		t := &v.Targets[i]
		target := &resourcepb.PlanTarget{Reference: toResourceReference(t.Reference), Revision: t.Revision}
		for _, c := range t.Changes {
			change := &resourcepb.PlanChange{Path: c.Path, Op: string(c.Op)}
			if c.Value != nil {
				change.Value = toValue(*c.Value)
			}
			target.Changes = append(target.Changes, change)
		}
		p.Targets = append(p.Targets, target)
	}
	for _, s := range v.Skipped {
		p.Skipped = append(p.Skipped, &resourcepb.PlanSkip{Reference: toResourceReference(s.Reference), Reason: s.Reason})
	}
	return p
}

func (d *adapterDecoder) actionPlan(p *resourcepb.ActionPlan) ActionPlan {
	if p == nil {
		d.fail("missing action plan")
		return ActionPlan{}
	}
	v := ActionPlan{Warnings: p.GetWarnings(), Blockers: p.GetBlockers()}
	for _, t := range p.GetTargets() {
		if t == nil {
			d.fail("missing plan target")
			return ActionPlan{}
		}
		target := PlanTarget{Reference: d.reference(t.GetReference()), Revision: t.GetRevision()}
		for _, c := range t.GetChanges() {
			if c == nil {
				d.fail("missing plan change")
				return ActionPlan{}
			}
			change := PlanChange{Path: c.GetPath(), Op: PlanOp(c.GetOp())}
			if c.GetValue() != nil {
				value := d.value(c.GetValue())
				change.Value = &value
			}
			target.Changes = append(target.Changes, change)
		}
		v.Targets = append(v.Targets, target)
	}
	for _, s := range p.GetSkipped() {
		if s == nil {
			d.fail("missing plan skip")
			return ActionPlan{}
		}
		v.Skipped = append(v.Skipped, PlanSkip{Reference: d.reference(s.GetReference()), Reason: s.GetReason()})
	}
	return v
}
