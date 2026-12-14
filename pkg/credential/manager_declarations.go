package credential

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type declarationIndex struct {
	owner string
	// Exact type IDs contain a slash; local issuer IDs cannot. Keep both
	// in one index so slot checks can still resolve types after checking issuers.
	ids map[string]struct{}
}

// Validate the same declarations on both sides. Keep errors useful to local
// authors without ever quoting peer-controlled strings (including field names).
// An admitted Go message has no unparsed fields. Explicitly reject them even
// when their bytes happen to encode a known tag: remarshal alone would admit
// that tag while the generated getter used to compile the registry misses it.
func checkDeclarations(owner string, in *pb.Inventory) error {
	if len(in.ProtoReflect().GetUnknown()) != 0 {
		return errors.New("credential inventory: unparsed wire fields")
	}
	typeDecls, issuerDecls := in.GetTypes(), in.GetIssuers()
	index := declarationIndex{owner: owner, ids: make(map[string]struct{}, len(typeDecls)+len(issuerDecls))}
	for i, d := range typeDecls {
		if err := checkType(owner, d); err != nil {
			return fmt.Errorf("types[%d].%w", i, err)
		}
		id := d.GetId()
		if _, exists := index.ids[id]; exists {
			return fmt.Errorf("types[%d].id: duplicate type ID", i)
		}
		index.ids[id] = struct{}{}
	}
	for i, d := range issuerDecls {
		if err := index.checkIssuer(d); err != nil {
			return fmt.Errorf("issuers[%d].%w", i, err)
		}
		id := d.GetId()
		if _, exists := index.ids[id]; exists {
			return fmt.Errorf("issuers[%d].id: duplicate issuer ID", i)
		}
		index.ids[id] = struct{}{}
	}
	return index.checkSlots("slots", in.GetSlots())
}

// A valid exact type ID uses its final dot to separate the entire plugin ID
// from the local name. Canonical types are never owned by an installed plugin.
func ownsPluginType(owner, id string) bool {
	return owner != "core" && id[:strings.LastIndexByte(id, '.')] == owner
}

func checkType(owner string, d *pb.Type) error {
	id := d.GetId()
	if !cw.ValidDeclaredTypeID(id) {
		return errors.New("id: invalid or reserved declared type ID")
	}
	if len(d.ProtoReflect().GetUnknown()) != 0 {
		return errors.New("descriptor: unparsed wire fields")
	}
	if !ownsPluginType(owner, id) {
		return errors.New("id: namespace differs from installed owner")
	}
	if d.Extends != nil && !cw.ValidTypeID(d.GetExtends()) {
		return errors.New("extends: invalid exact base type ID")
	}
	if err := checkHeading(d.GetTitle(), d.GetDescription(), d.GetCategory(), d.GetIcon()); err != nil {
		return err
	}
	if err := checkGroups(d.GetGroups()); err != nil {
		return err
	}
	return checkFields(d.GetFields())
}

func checkFields(fields []*pb.Field) error {
	return checkFieldList("fields", cw.MaxMaterialFields, fields, true)
}

// checkFieldList validates one list of field declarations. path is the static
// diagnostic name of the list; a diagnostic never quotes a peer's text. groups
// says whether the fields may name a group, as those of a type may.
func checkFieldList(path string, limit int, fields []*pb.Field, groups bool) error {
	if len(fields) > limit {
		return errors.New(path + ": too many fields")
	}
	seen := make(map[string]struct{}, len(fields))
	for i, f := range fields {
		name := f.GetName()
		if !cw.ValidFieldName(name) {
			return fmt.Errorf("%s[%d].name: invalid field name", path, i)
		}
		if len(f.ProtoReflect().GetUnknown()) != 0 {
			return fmt.Errorf("%s[%d]: unparsed wire fields", path, i)
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("%s[%d].name: duplicate field name", path, i)
		}
		seen[name] = struct{}{}
		if v := f.GetFormat(); len(v) > cw.MaxIDBytes || v != "" && !cw.ValidText(v) {
			return fmt.Errorf("%s[%d].format: invalid format identifier", path, i)
		}
		if err := checkFieldPresentation(f, groups); err != nil {
			return fmt.Errorf("%s[%d].%w", path, i, err)
		}
	}
	return nil
}

// A parameter is a setting, never a secret, and takes one short line of text.
// A secret or multiline declaration would describe a value the SDK must refuse.
func checkParameterDeclarations(parameters []*pb.Field) error {
	if err := checkFieldList("parameters", cw.MaxParameters, parameters, false); err != nil {
		return err
	}
	for i, f := range parameters {
		if f.GetSecret() || f.GetMultiline() {
			return fmt.Errorf("parameters[%d]: a parameter is neither secret nor multiline", i)
		}
	}
	return nil
}

func (index declarationIndex) checkIssuer(d *pb.Issuer) error {
	class, inputs, kinds := d.GetRevocationClass(), d.GetRequires(), d.GetInteractionKinds()
	switch {
	case !cw.ValidIssuer(d.GetId()):
		return errors.New("id: invalid local issuer ID")
	case d.GetId() == cw.StoredIssuer:
		return errors.New("id: reserved issuer ID")
	case len(d.ProtoReflect().GetUnknown()) != 0:
		return errors.New("descriptor: unparsed wire fields")
	case !cw.ValidTypeID(d.GetProduces()):
		return errors.New("produces: invalid exact type ID")
	case !cw.ValidRevocation(class):
		return errors.New("revocation: unknown revocation class")
	case (class == cw.Explicit || class == cw.Verified) && !d.GetRevokes():
		return errors.New("revoke: callback required for this revocation class")
	case class == cw.Verified && !d.GetObserves():
		return errors.New("observe: callback required for verified revocation")
	case len(inputs) > cw.MaxParentLeases:
		return errors.New("requires: too many input slots")
	case len(kinds) > cw.MaxPromptKinds:
		return errors.New("interaction: too many prompt kinds")
	case d.GetSignsIn() && len(kinds) == 0:
		return errors.New("signs_in: an issuer that signs in connections declares an interaction kind")
	case d.GetSignsIn() && (len(inputs) != 0 || len(d.GetParameters()) != 0):
		return errors.New("signs_in: an issuer that signs in connections takes no inputs and no parameters")
	}
	if err := checkHeading(d.GetTitle(), d.GetDescription(), d.GetCategory(), d.GetIcon()); err != nil {
		return err
	}
	for i, kind := range kinds {
		if !cw.ValidPromptKind(kind) {
			return fmt.Errorf("interaction[%d]: unknown prompt kind", i)
		}
		if slices.Contains(kinds[:i], kind) {
			return fmt.Errorf("interaction[%d]: duplicate prompt kind", i)
		}
	}
	if err := checkParameterDeclarations(d.GetParameters()); err != nil {
		return err
	}
	return index.checkSlots("requires", inputs)
}

// list is a static diagnostic path. The containing message has already
// bounded this slot list (MaxSlots for consumers, MaxParentLeases for inputs).
func (index declarationIndex) checkSlots(list string, slots []*pb.Slot) error {
	names := make(map[string]struct{}, len(slots))
	for i, s := range slots {
		name := s.GetName()
		if !cw.ValidSlot(name) {
			return fmt.Errorf("%s[%d].name: invalid slot name", list, i)
		}
		if len(s.ProtoReflect().GetUnknown()) != 0 {
			return fmt.Errorf("%s[%d]: unparsed wire fields", list, i)
		}
		if _, exists := names[name]; exists {
			return fmt.Errorf("%s[%d].name: duplicate slot name", list, i)
		}
		names[name] = struct{}{}
		if err := checkSlotPresentation(s); err != nil {
			return fmt.Errorf("%s[%d].%w", list, i, err)
		}
		if err := index.checkAccepts(s.GetAccepts()); err != nil {
			return fmt.Errorf("%s[%d].%w", list, i, err)
		}
	}
	return nil
}

func (index declarationIndex) checkAccepts(accepts []string) error {
	if len(accepts) == 0 || len(accepts) > cw.MaxTypes {
		return errors.New("accepts: require a nonempty, bounded type list")
	}
	accepted := make(map[string]struct{}, len(accepts))
	for i, id := range accepts {
		if !cw.ValidTypeID(id) {
			return fmt.Errorf("accepts[%d]: invalid exact type ID", i)
		}
		// A foreign reference can resolve at binding time. No other plugin
		// can provide an undeclared type from this inventory's namespace.
		if _, declared := index.ids[id]; !declared && ownsPluginType(index.owner, id) {
			return fmt.Errorf("accepts[%d]: type not declared by installed owner", i)
		}
		if _, exists := accepted[id]; exists {
			return fmt.Errorf("accepts[%d]: duplicate accepted type", i)
		}
		accepted[id] = struct{}{}
	}
	return nil
}
