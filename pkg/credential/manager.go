package credential

import (
	"errors"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Inventory lists the plugin's declarations in registration order. It contains
// neither callbacks nor credential instances. A declaration is not a grant.
type Inventory struct {
	Types   []TypeDeclaration
	Issuers []IssuerDeclaration
	Slots   []Slot
}

// TypeDeclaration describes a type's own fields. Its exact base supplies the
// inherited fields. Imports and Describes advertise optional implementations.
type TypeDeclaration struct {
	ID        string
	Extends   string
	Fields    []Field
	Imports   bool
	Describes bool
}

// IssuerDeclaration describes one issuer, not a candidate or an issued lease.
// Renews advertises extension of an existing grant, not re-issue.
type IssuerDeclaration struct {
	ID          string
	Produces    string
	Requires    []Slot
	Revocation  RevocationClass
	Interaction []PromptKind
	Renews      bool
	Revokes     bool
	Observes    bool
}

// Manager holds a validated, immutable declaration snapshot and, on the
// plugin side only, the author callbacks. Build it before serving requests.
type Manager struct {
	types       map[string]Type
	issuers     map[string]Issuer
	inventory   *pb.Inventory
	features    []protocol.Feature
	schemas     map[string]*materialSchema
	issuerDecls map[string]*pb.Issuer
	sources     *sourceStore
	binding     pluginBinding
}

// NewManager validates declarations against the installed plugin ID. It does
// not register a transport, invoke callbacks, or retain caller-owned slices.
// Registration diagnostics identify declaration indices, never rejected data.
func NewManager(owner string, opts PluginOpts) (*Manager, error) {
	if !cw.ValidPluginID(owner) {
		return nil, errors.New("credential owner: invalid installed plugin ID")
	}
	if err := inventoryCounts(len(opts.Types), len(opts.Issuers), len(opts.Slots)); err != nil {
		return nil, err
	}
	inventory, err := authorInventory(opts)
	if err != nil {
		return nil, err
	}
	return compileInventory(owner, inventory, &opts)
}

// managerFromInventory requires the expected installed owner from the host,
// never an identity inferred from a peer's declarations. Keep advertised flags
// intact without inventing handlers the host cannot call locally.
func managerFromInventory(owner string, inventory *pb.Inventory) (*Manager, error) {
	if !cw.ValidPluginID(owner) {
		return nil, errors.New("credential owner: invalid installed plugin ID")
	}
	if inventory.GetVersion() != protocol.Version {
		return nil, protocol.ErrUnsupportedVersion
	}
	err := inventoryCounts(len(inventory.GetTypes()), len(inventory.GetIssuers()), len(inventory.GetSlots()))
	if err != nil {
		return nil, err
	}
	return compileInventory(owner, inventory, nil)
}

func inventoryCounts(types, issuers, slots int) error {
	switch {
	case types > cw.MaxTypes:
		return errors.New("types: too many declarations")
	case issuers > cw.MaxIssuers:
		return errors.New("issuers: too many declarations")
	case slots > cw.MaxSlots:
		return errors.New("slots: too many declarations")
	case types == 0 && issuers == 0 && slots == 0:
		return errors.New("credential inventory: declare at least one type, issuer or slot")
	default:
		return nil
	}
}

// authorInventory borrows accepts lists until the entire inventory passes
// admission. Bound every other collection before allocating its wire shape.
func authorInventory(opts PluginOpts) (*pb.Inventory, error) {
	out := &pb.Inventory{
		Version: protocol.Version,
		Types:   make([]*pb.Type, len(opts.Types)),
		Issuers: make([]*pb.Issuer, len(opts.Issuers)),
	}
	for i, t := range opts.Types {
		if t.Validate == nil {
			return nil, fmt.Errorf("types[%d].validate: callback is required", i)
		}
		if len(t.Fields) > cw.MaxMaterialFields {
			return nil, fmt.Errorf("types[%d].fields: too many fields", i)
		}
		d := &pb.Type{
			Id: t.ID, Fields: convertList(t.Fields, toField), Imports: t.Import != nil, Describes: t.Describe != nil,
		}
		if t.Extends != "" {
			d.Extends = proto.String(t.Extends)
		}
		out.Types[i] = d
	}
	for i, issuer := range opts.Issuers {
		switch {
		case issuer.Discover == nil:
			return nil, fmt.Errorf("issuers[%d].discover: callback is required", i)
		case issuer.Issue == nil:
			return nil, fmt.Errorf("issuers[%d].issue: callback is required", i)
		case len(issuer.Requires) > cw.MaxParentLeases:
			return nil, fmt.Errorf("issuers[%d].requires: too many input slots", i)
		case len(issuer.Interaction) > cw.MaxPromptKinds:
			return nil, fmt.Errorf("issuers[%d].interaction: too many prompt kinds", i)
		}
		out.Issuers[i] = &pb.Issuer{
			Id:               issuer.ID,
			Produces:         issuer.Produces,
			Requires:         convertList(issuer.Requires, toSlot),
			RevocationClass:  string(issuer.Revocation),
			InteractionKinds: convertList(issuer.Interaction, func(k PromptKind) string { return string(k) }),
			Renews:           issuer.Renew != nil,
			Revokes:          issuer.Revoke != nil,
			Observes:         issuer.Observe != nil,
		}
	}
	out.Slots = convertList(opts.Slots, toSlot)
	return out, nil
}

func toField(f Field) *pb.Field {
	return &pb.Field{Name: f.Name, Secret: f.Secret, Required: f.Required, Format: f.Format, Multiline: f.Multiline}
}

func fromField(f *pb.Field) Field {
	return Field{
		Name: f.GetName(), Secret: f.GetSecret(), Required: f.GetRequired(),
		Format: f.GetFormat(), Multiline: f.GetMultiline(),
	}
}

func toSlot(s Slot) *pb.Slot   { return &pb.Slot{Name: s.Name, Accepts: s.Accepts} }
func fromSlot(s *pb.Slot) Slot { return Slot{Name: s.GetName(), Accepts: s.GetAccepts()} }

func detachAccepts(slots []*pb.Slot) {
	for _, s := range slots {
		s.Accepts = slices.Clone(s.GetAccepts())
	}
}

func compileInventory(owner string, inventory *pb.Inventory, local *PluginOpts) (*Manager, error) {
	if err := checkDeclarations(owner, inventory); err != nil {
		return nil, err
	}
	// Includes aggregate bytes, fields and nodes, optional presence, and
	// unknown tags anywhere in a hostile reply. Do not clone before admission.
	if !admitFrame(inventory) {
		return nil, errors.New("credential inventory: unsupported fields or aggregate wire limit exceeded")
	}
	if local == nil {
		inventory = proto.CloneOf(inventory)
	} else {
		detachAccepts(inventory.GetSlots())
		for _, issuer := range inventory.GetIssuers() {
			detachAccepts(issuer.GetRequires())
		}
	}
	typeDecls, issuerDecls := inventory.GetTypes(), inventory.GetIssuers()
	const declarationFeatures = 6 // Material, callback, three roles and optional prompts.
	m := &Manager{
		inventory:   inventory,
		types:       make(map[string]Type, len(typeDecls)),
		issuers:     make(map[string]Issuer, len(issuerDecls)),
		issuerDecls: make(map[string]*pb.Issuer, len(issuerDecls)),
		schemas:     make(map[string]*materialSchema, len(typeDecls)),
		features:    make([]protocol.Feature, 0, declarationFeatures),
	}
	for i, d := range typeDecls {
		t := Type{ID: d.GetId(), Extends: d.GetExtends(), Fields: convertList(d.GetFields(), fromField)}
		if local != nil {
			author := &local.Types[i]
			t.Validate, t.Import, t.Describe = author.Validate, author.Import, author.Describe
		}
		m.types[t.ID] = t
	}
	var prompts bool
	for i, d := range issuerDecls {
		prompts = prompts || len(d.GetInteractionKinds()) != 0
		issuer := Issuer{
			ID:          d.GetId(),
			Produces:    d.GetProduces(),
			Requires:    convertList(d.GetRequires(), fromSlot),
			Revocation:  RevocationClass(d.GetRevocationClass()),
			Interaction: convertList(d.GetInteractionKinds(), func(k string) PromptKind { return PromptKind(k) }),
		}
		if local != nil {
			author := &local.Issuers[i]
			issuer.Discover, issuer.Issue, issuer.Renew = author.Discover, author.Issue, author.Renew
			issuer.Revoke, issuer.Observe = author.Revoke, author.Observe
		}
		m.issuers[issuer.ID], m.issuerDecls[issuer.ID] = issuer, d
	}
	if err := m.compileSchemas(); err != nil {
		return nil, err
	}
	// Predict the exact advertisement from the same pinned declarations on both sides.
	m.features = append(m.features, protocol.FeatureHostCallback)
	if len(m.issuers) != 0 {
		m.features = append(m.features, protocol.FeatureIssuers)
	}
	m.features = append(m.features, protocol.FeatureMaterial)
	if prompts {
		m.features = append(m.features, protocol.FeaturePrompt)
	}
	if len(inventory.GetSlots()) != 0 {
		m.features = append(m.features, protocol.FeatureSlots)
	}
	if len(m.types) != 0 {
		m.features = append(m.features, protocol.FeatureTypes)
	}
	return m, nil
}

// Both lookups return internal, read-only declarations; canonical types have
// no plugin-owned declaration. Never hand these pointers to host callers.
func (m *Manager) typeDeclaration(id string) *pb.Type {
	if s := m.schemas[id]; s != nil {
		return s.declaration
	}
	return nil
}

func (m *Manager) issuerDeclaration(id string) *pb.Issuer { return m.issuerDecls[id] }

// declarations returns a fully caller-owned public snapshot, including every
// nested list. In particular, optional flags come from the admitted descriptor,
// not the presence of local callbacks (there are none on the host).
func (m *Manager) declarations() Inventory {
	return Inventory{
		Types: convertList(m.inventory.GetTypes(), func(d *pb.Type) TypeDeclaration {
			t := m.types[d.GetId()]
			return TypeDeclaration{
				ID: t.ID, Extends: t.Extends, Fields: slices.Clone(t.Fields),
				Imports: d.GetImports(), Describes: d.GetDescribes(),
			}
		}),
		Issuers: convertList(m.inventory.GetIssuers(), func(d *pb.Issuer) IssuerDeclaration {
			issuer := m.issuers[d.GetId()]
			return IssuerDeclaration{
				ID: issuer.ID, Produces: issuer.Produces, Requires: convertList(d.GetRequires(), snapshotSlot),
				Revocation: issuer.Revocation, Interaction: slices.Clone(issuer.Interaction),
				Renews: d.GetRenews(), Revokes: d.GetRevokes(), Observes: d.GetObserves(),
			}
		}),
		Slots: convertList(m.inventory.GetSlots(), snapshotSlot),
	}
}

func snapshotSlot(s *pb.Slot) Slot {
	return Slot{Name: s.GetName(), Accepts: slices.Clone(s.GetAccepts())}
}
