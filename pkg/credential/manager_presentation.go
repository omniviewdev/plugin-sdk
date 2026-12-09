package credential

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func toChoice(c Choice) *pb.Choice   { return &pb.Choice{Value: c.Value, Label: c.Label} }
func fromChoice(c *pb.Choice) Choice { return Choice{Value: c.GetValue(), Label: c.GetLabel()} }

func toGroup(g FieldGroup) *pb.FieldGroup {
	return &pb.FieldGroup{Name: g.Name, Title: g.Title, Collapsed: g.Collapsed}
}

func fromGroup(g *pb.FieldGroup) FieldGroup {
	return FieldGroup{Name: g.GetName(), Title: g.GetTitle(), Collapsed: g.GetCollapsed()}
}

// cloneFields copies a list of fields and the choices of each, so that the copy shares no slice.
func cloneFields(fields []Field) []Field {
	out := slices.Clone(fields)
	for i := range out {
		out[i].Choices = slices.Clone(out[i].Choices)
	}
	return out
}

// presents reports whether the field carries presentation.
func (f Field) presents() bool {
	return f.Label != "" || f.Help != "" || f.Placeholder != "" || f.Group != "" || f.Default != "" ||
		f.Order != 0 || len(f.Choices) != 0
}

func fieldPresents(f *pb.Field) bool {
	return f.GetLabel() != "" || f.GetHelp() != "" || f.GetPlaceholder() != "" || f.GetGroup() != "" ||
		f.GetDefaultValue() != "" || f.GetOrder() != 0 || len(f.GetChoices()) != 0
}

func slotPresents(s *pb.Slot) bool { return s.GetTitle() != "" || s.GetDescription() != "" }

func typePresents(d *pb.Type) bool {
	return d.GetTitle() != "" || d.GetDescription() != "" || d.GetCategory() != "" || d.GetIcon() != "" ||
		len(d.GetGroups()) != 0 || slices.ContainsFunc(d.GetFields(), fieldPresents)
}

func issuerPresents(d *pb.Issuer) bool {
	return d.GetTitle() != "" || d.GetDescription() != "" || d.GetCategory() != "" || d.GetIcon() != "" ||
		slices.ContainsFunc(d.GetRequires(), slotPresents) || slices.ContainsFunc(d.GetParameters(), fieldPresents)
}

// inventoryPresents reports whether any declaration carries presentation: whether the inventory needs
// credential.presentation.v1 to be sent as it is.
func inventoryPresents(in *pb.Inventory) bool {
	return slices.ContainsFunc(in.GetTypes(), typePresents) || slices.ContainsFunc(in.GetIssuers(), issuerPresents) ||
		slices.ContainsFunc(in.GetSlots(), slotPresents)
}

func clearField(f *pb.Field) {
	f.Label, f.Help, f.Placeholder, f.Group, f.DefaultValue, f.Order, f.Choices = "", "", "", "", "", 0, nil
}

func clearSlots(slots []*pb.Slot) {
	for _, s := range slots {
		s.Title, s.Description = "", ""
	}
}

// withoutPresentation returns a copy of the inventory as a peer which did not negotiate
// credential.presentation.v1 can read it: every member the extension admits is cleared, and nothing
// else changes. It is what a plugin built before the extension declared.
func withoutPresentation(in *pb.Inventory) *pb.Inventory {
	out := proto.CloneOf(in)
	for _, d := range out.GetTypes() {
		d.Title, d.Description, d.Category, d.Icon, d.Groups = "", "", "", "", nil
		for _, f := range d.GetFields() {
			clearField(f)
		}
	}
	for _, d := range out.GetIssuers() {
		d.Title, d.Description, d.Category, d.Icon = "", "", "", ""
		clearSlots(d.GetRequires())
		for _, f := range d.GetParameters() {
			clearField(f)
		}
	}
	clearSlots(out.GetSlots())
	return out
}

// presentationText reports whether a member of presentation text is omitted or admissible: plain text
// within its limit. A static answer: a diagnostic never quotes the text.
func presentationText(value string, limit int) bool {
	return value == "" || requiredPresentation(value, limit)
}

func requiredPresentation(value string, limit int) bool {
	return len(value) <= limit && cw.ValidPresentation(value)
}

// checkHeading checks the presentation a type and an issuer share. Diagnostics name the member, never its text.
func checkHeading(title, description, category, icon string) error {
	switch {
	case !presentationText(title, cw.MaxTitleBytes):
		return errors.New("title: invalid presentation text")
	case !presentationText(description, cw.MaxHelpBytes):
		return errors.New("description: invalid presentation text")
	case category != "" && !cw.ValidCategory(category):
		return errors.New("category: not one of the closed list")
	case icon != "" && !cw.ValidIconID(icon):
		return errors.New("icon: invalid glyph ID")
	default:
		return nil
	}
}

func checkSlotPresentation(s *pb.Slot) error {
	switch {
	case !presentationText(s.GetTitle(), cw.MaxTitleBytes):
		return errors.New("title: invalid presentation text")
	case !presentationText(s.GetDescription(), cw.MaxHelpBytes):
		return errors.New("description: invalid presentation text")
	default:
		return nil
	}
}

func checkGroups(groups []*pb.FieldGroup) error {
	if len(groups) > cw.MaxGroups {
		return errors.New("groups: too many groups")
	}
	for i, g := range groups {
		switch {
		case len(g.ProtoReflect().GetUnknown()) != 0:
			return fmt.Errorf("groups[%d]: unparsed wire fields", i)
		case !cw.ValidGroupName(g.GetName()):
			return fmt.Errorf("groups[%d].name: invalid group name", i)
		case !requiredPresentation(g.GetTitle(), cw.MaxTitleBytes):
			return fmt.Errorf("groups[%d].title: a title of presentation text is required", i)
		case slices.ContainsFunc(groups[:i], func(o *pb.FieldGroup) bool { return o.GetName() == g.GetName() }):
			return fmt.Errorf("groups[%d].name: duplicate group name", i)
		}
	}
	return nil
}

// checkFieldPresentation checks the presentation of one declared field, wire form. groups says whether
// the field belongs to a type, which has groups, rather than to an issuer's parameters, which has none.
func checkFieldPresentation(f *pb.Field, groups bool) error {
	if len(f.GetChoices()) > cw.MaxChoices {
		return errors.New("choices: too many choices")
	}
	for i, c := range f.GetChoices() {
		if len(c.ProtoReflect().GetUnknown()) != 0 {
			return fmt.Errorf("choices[%d]: unparsed wire fields", i)
		}
	}
	return checkFieldMembers(fromField(f), groups)
}

// checkFieldMembers checks each presentation member of a field on its own and then that they agree.
func checkFieldMembers(f Field, groups bool) error {
	switch {
	case !presentationText(f.Label, cw.MaxTitleBytes):
		return errors.New("label: invalid presentation text")
	case !presentationText(f.Help, cw.MaxHelpBytes):
		return errors.New("help: invalid presentation text")
	case !presentationText(f.Placeholder, cw.MaxPlaceholderBytes):
		return errors.New("placeholder: invalid presentation text")
	case f.Group != "" && !groups:
		return errors.New("group: only the field of a type belongs to a group")
	case f.Group != "" && !cw.ValidGroupName(f.Group):
		return errors.New("group: invalid group name")
	case !presentationText(f.Default, cw.MaxDefaultBytes):
		return errors.New("default: invalid presentation text")
	case f.Order > cw.MaxFieldOrder:
		return errors.New("order: out of range")
	}
	for i, c := range f.Choices {
		switch {
		case !requiredPresentation(c.Value, cw.MaxChoiceValueBytes):
			return fmt.Errorf("choices[%d].value: invalid presentation text", i)
		case !requiredPresentation(c.Label, cw.MaxTitleBytes):
			return fmt.Errorf("choices[%d].label: invalid presentation text", i)
		case slices.ContainsFunc(f.Choices[:i], func(o Choice) bool { return o.Value == c.Value }):
			return fmt.Errorf("choices[%d].value: duplicate choice", i)
		}
	}
	return checkFieldCoherence(f)
}

// checkFieldCoherence checks that the members of one effective field agree: a form shows a default
// and choices in a control which a secret or multiline field does not have, and a default which is not
// among the choices could not be picked.
func checkFieldCoherence(f Field) error {
	switch {
	case (f.Secret || f.Multiline) && (f.Default != "" || len(f.Choices) != 0):
		return errors.New("default: a secret or multiline field has no default and no choices")
	case f.Default != "" && len(f.Choices) != 0 &&
		!slices.ContainsFunc(f.Choices, func(c Choice) bool { return c.Value == f.Default }):
		return errors.New("default: not one of the choices")
	default:
		return nil
	}
}

// inheritPresentation gives a field which repeats an inherited one what it leaves empty from the
// inherited field. What it states replaces the base's; Choices as a whole list. A default and
// choices are hints for a control which a secret or multiline field has not, so a field which the
// subtype makes one of them inherits neither: a declaration which made a canonical field secret
// before presentation existed stays valid. One which states them is refused by checkFieldCoherence.
func inheritPresentation(f, base Field) Field {
	f.Label = cmp.Or(f.Label, base.Label)
	f.Help = cmp.Or(f.Help, base.Help)
	f.Placeholder = cmp.Or(f.Placeholder, base.Placeholder)
	f.Group = cmp.Or(f.Group, base.Group)
	f.Order = cmp.Or(f.Order, base.Order)
	if f.Secret || f.Multiline {
		return f
	}
	f.Default = cmp.Or(f.Default, base.Default)
	if len(f.Choices) == 0 {
		f.Choices = base.Choices
	}
	return f
}

// mergeGroups returns the groups of a subtype: those of its base and its own, which replace one of
// the same name.
func mergeGroups(base, own []FieldGroup) ([]FieldGroup, error) {
	if len(own) == 0 {
		return base, nil
	}
	out := slices.Clone(base)
	for _, g := range own {
		if i := slices.IndexFunc(out, func(o FieldGroup) bool { return o.Name == g.Name }); i >= 0 {
			out[i] = g
			continue
		}
		if len(out) >= cw.MaxGroups {
			return nil, errors.New("groups: effective schema exceeds group limit")
		}
		out = append(out, g)
	}
	return out, nil
}

// checkGroupReferences checks that every group a declared field names is one of the type's groups,
// declared by it or inherited. Inherited fields were checked against their own type.
func checkGroupReferences(own []Field, groups []FieldGroup) error {
	for i, f := range own {
		if f.Group != "" && !slices.ContainsFunc(groups, func(g FieldGroup) bool { return g.Name == f.Group }) {
			return fmt.Errorf("fields[%d].group: not a group of the type or its base", i)
		}
	}
	return nil
}

// boundPresentation refuses, before any conversion, a list of fields whose choices are beyond what
// any peer admits, so a hostile or mistaken declaration never costs an allocation first.
func boundPresentation(path string, fields []Field) error {
	for i, f := range fields {
		if len(f.Choices) > cw.MaxChoices {
			return fmt.Errorf("%s[%d].choices: too many choices", path, i)
		}
	}
	return nil
}
