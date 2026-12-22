package credential

import (
	"errors"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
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
// Title, Description, Category, Icon and Groups are the type's own presentation,
// as declared; they are empty when the plugin declared none or the peers did not
// negotiate credential.presentation.v1. Presentation is not inherited by a type:
// only its fields inherit, from their base (see [Field]).
type TypeDeclaration struct {
	ID        string
	Extends   string
	Fields    []Field
	Imports   bool
	Describes bool

	Title       string
	Description string
	Category    string
	Icon        string
	Groups      []FieldGroup
}

// IssuerDeclaration describes one issuer, not a candidate or an issued lease.
// Renews advertises extension of an existing grant, not re-issue. Parameters
// are the typed settings a host collects and supplies with every Issue. SignsIn
// says that the issuer signs in the plugin's own connections (see
// [Issuer.SignsIn]); it is false unless the peers negotiated credential.prompt.v1.
// Title, Description, Category and Icon are its presentation, empty unless the
// peers negotiated credential.presentation.v1 and the plugin declared it.
type IssuerDeclaration struct {
	ID          string
	Produces    string
	Requires    []Slot
	Parameters  []Field
	Revocation  RevocationClass
	Interaction []PromptKind
	SignsIn     bool
	Renews      bool
	Revokes     bool
	Observes    bool

	Title       string
	Description string
	Category    string
	Icon        string
}

// Manager holds a validated, immutable declaration snapshot and, on the
// plugin side only, the author callbacks. Build it before serving requests.
type Manager struct {
	types     map[string]Type
	issuers   map[string]Issuer
	inventory *pb.Inventory
	// features are the first release's features the declarations imply; extensions are the
	// later ones this SDK implements for those roles, offered only in answer to an offer. needs
	// are the extensions the declarations themselves use: a peer which did not negotiate one
	// is not shown them. Both lists are in lexical order.
	features    []protocol.Feature
	extensions  []protocol.Feature
	needs       []protocol.Feature
	schemas     map[string]*materialSchema
	issuerDecls map[string]*pb.Issuer
	sources     *sourceStore
	binding     pluginBinding
	// presents is whether the declarations carry presentation; plain is the inventory shown to a
	// peer which did not negotiate credential.presentation.v1: the same without it, and the
	// inventory itself when it carries none. A host's manager keeps the inventory it was sent.
	presents bool
	plain    *pb.Inventory
	// signsIn is whether an issuer signs in the plugin's connections, which only a peer that
	// negotiated credential.prompt.v1 is shown.
	signsIn bool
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
	if inventory.GetVersion() != contract.CredentialWire {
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
		Version: contract.CredentialWire,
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
		if len(t.Groups) > cw.MaxGroups {
			return nil, fmt.Errorf("types[%d].groups: too many groups", i)
		}
		if err := boundPresentation(fmt.Sprintf("types[%d].fields", i), t.Fields); err != nil {
			return nil, err
		}
		d := &pb.Type{
			Id: t.ID, Fields: convertList(t.Fields, toField), Imports: t.Import != nil, Describes: t.Describe != nil,
			Title: t.Title, Description: t.Description, Category: t.Category, Icon: t.Icon,
			Groups: convertList(t.Groups, toGroup),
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
		case len(issuer.Parameters) > cw.MaxParameters:
			return nil, fmt.Errorf("issuers[%d].parameters: too many fields", i)
		case len(issuer.Interaction) > cw.MaxPromptKinds:
			return nil, fmt.Errorf("issuers[%d].interaction: too many prompt kinds", i)
		}
		if err := boundPresentation(fmt.Sprintf("issuers[%d].parameters", i), issuer.Parameters); err != nil {
			return nil, err
		}
		out.Issuers[i] = &pb.Issuer{
			Id:               issuer.ID,
			Produces:         issuer.Produces,
			Requires:         convertList(issuer.Requires, toSlot),
			RevocationClass:  string(issuer.Revocation),
			InteractionKinds: convertList(issuer.Interaction, func(k PromptKind) string { return string(k) }),
			SignsIn:          issuer.SignsIn,
			Renews:           issuer.Renew != nil,
			Revokes:          issuer.Revoke != nil,
			Observes:         issuer.Observe != nil,
			Parameters:       convertList(issuer.Parameters, toField),
			Title:            issuer.Title,
			Description:      issuer.Description,
			Category:         issuer.Category,
			Icon:             issuer.Icon,
		}
	}
	out.Slots = convertList(opts.Slots, toSlot)
	return out, nil
}

func toField(f Field) *pb.Field {
	return &pb.Field{
		Name: f.Name, Secret: f.Secret, Required: f.Required, Format: f.Format, Multiline: f.Multiline,
		Label: f.Label, Help: f.Help, Placeholder: f.Placeholder, Group: f.Group, DefaultValue: f.Default,
		Order: f.Order, Choices: convertList(f.Choices, toChoice),
	}
}

func fromField(f *pb.Field) Field {
	return Field{
		Name: f.GetName(), Secret: f.GetSecret(), Required: f.GetRequired(),
		Format: f.GetFormat(), Multiline: f.GetMultiline(),
		Label: f.GetLabel(), Help: f.GetHelp(), Placeholder: f.GetPlaceholder(), Group: f.GetGroup(),
		Default: f.GetDefaultValue(), Order: f.GetOrder(), Choices: convertList(f.GetChoices(), fromChoice),
	}
}

func toSlot(s Slot) *pb.Slot {
	return &pb.Slot{Name: s.Name, Accepts: s.Accepts, Title: s.Title, Description: s.Description}
}

func fromSlot(s *pb.Slot) Slot {
	return Slot{Name: s.GetName(), Accepts: s.GetAccepts(), Title: s.GetTitle(), Description: s.GetDescription()}
}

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
		t := Type{
			ID: d.GetId(), Extends: d.GetExtends(), Fields: convertList(d.GetFields(), fromField),
			Title: d.GetTitle(), Description: d.GetDescription(), Category: d.GetCategory(), Icon: d.GetIcon(),
			Groups: convertList(d.GetGroups(), fromGroup),
		}
		if local != nil {
			author := &local.Types[i]
			t.Validate, t.Import, t.Describe = author.Validate, author.Import, author.Describe
		}
		m.types[t.ID] = t
	}
	var prompts bool
	for i, d := range issuerDecls {
		prompts = prompts || len(d.GetInteractionKinds()) != 0
		m.signsIn = m.signsIn || d.GetSignsIn()
		issuer := Issuer{
			ID:          d.GetId(),
			Produces:    d.GetProduces(),
			Requires:    convertList(d.GetRequires(), fromSlot),
			Parameters:  convertList(d.GetParameters(), fromField),
			Revocation:  RevocationClass(d.GetRevocationClass()),
			Interaction: convertList(d.GetInteractionKinds(), func(k string) PromptKind { return PromptKind(k) }),
			SignsIn:     d.GetSignsIn(),
			Title:       d.GetTitle(),
			Description: d.GetDescription(),
			Category:    d.GetCategory(),
			Icon:        d.GetIcon(),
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
	m.extensions, m.needs = extensionsFor(inventory)
	m.presents, m.plain = inventoryPresents(inventory), inventory
	if local != nil && m.presents {
		m.plain = withoutPresentation(inventory)
	}
	return m, nil
}

// extensionsFor lists, in lexical order, the extensions this SDK implements for the
// declared roles and the subset the declarations themselves use. An extension refines
// a role and is listed only with it; the AWS type and presentation refine every role.
// Presentation is never needed: a peer which did not negotiate it is shown the
// declarations without it. Both peers derive the same lists from the same pinned declarations.
func extensionsFor(inventory *pb.Inventory) (implemented, needed []protocol.Feature) {
	issuers := len(inventory.GetIssuers()) != 0
	if issuers {
		implemented = append(implemented, protocol.FeatureAudience)
	}
	implemented = append(implemented, protocol.FeatureAWSCredentials)
	if issuers {
		implemented = append(implemented, protocol.FeatureLeaseInputs, protocol.FeatureParameters)
	}
	implemented = append(implemented, protocol.FeaturePresentation)
	if issuers {
		implemented = append(implemented, protocol.FeatureRevocationHandle)
	}
	if len(inventory.GetSlots()) != 0 {
		implemented = append(implemented, protocol.FeatureTarget)
	}
	if referencesType(inventory, cw.AWSCredentials) {
		needed = append(needed, protocol.FeatureAWSCredentials)
	}
	if slices.ContainsFunc(inventory.GetIssuers(), func(d *pb.Issuer) bool { return len(d.GetParameters()) != 0 }) {
		needed = append(needed, protocol.FeatureParameters)
	}
	return implemented, needed
}

// referencesType reports whether any declaration names the exact type ID: a base,
// an issuer's output or an accepted type of a consumer slot or issuer input.
func referencesType(inventory *pb.Inventory, id string) bool {
	accepts := func(slots []*pb.Slot) bool {
		return slices.ContainsFunc(slots, func(s *pb.Slot) bool { return slices.Contains(s.GetAccepts(), id) })
	}
	return accepts(inventory.GetSlots()) ||
		slices.ContainsFunc(inventory.GetTypes(), func(d *pb.Type) bool { return d.GetExtends() == id }) ||
		slices.ContainsFunc(inventory.GetIssuers(), func(d *pb.Issuer) bool {
			return d.GetProduces() == id || accepts(d.GetRequires())
		})
}

// advertise lists the features a plugin names in answer to a host's offer: the
// first release's features its declarations imply, exactly as it always did, and
// each extension the host offered that the plugin implements. A host which
// predates the extensions offers none, so it hears no name it does not know.
func (m *Manager) advertise(offer []protocol.Feature) []protocol.Feature {
	out := slices.Clone(m.features)
	for _, f := range m.extensions {
		if slices.Contains(offer, f) {
			out = append(out, f)
		}
	}
	return out
}

// shownTo returns a copy of the declarations as a peer with this agreement reads
// them: without presentation unless it negotiated credential.presentation.v1, and
// without the sign-in of an issuer unless it negotiated credential.prompt.v1. Each
// is what a plugin built before it declared.
func (m *Manager) shownTo(agreed []protocol.Feature) *pb.Inventory {
	shown := m.inventory
	if !slices.Contains(agreed, protocol.FeaturePresentation) {
		shown = m.plain
	}
	shown = proto.CloneOf(shown)
	if !slices.Contains(agreed, protocol.FeaturePrompt) {
		for _, d := range shown.GetIssuers() {
			d.SignsIn = false
		}
	}
	return shown
}

// implies reports whether these declarations can support the feature: a role they
// declare or an extension that refines one.
func (m *Manager) implies(f protocol.Feature) bool {
	return slices.Contains(m.features, f) || slices.Contains(m.extensions, f)
}

// usableWith reports whether every extension the declarations use was negotiated.
// A peer for which it is false is not shown the declarations.
func (m *Manager) usableWith(agreed []protocol.Feature) bool {
	return !slices.ContainsFunc(m.needs, func(f protocol.Feature) bool { return !slices.Contains(agreed, f) })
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
				ID: t.ID, Extends: t.Extends, Fields: cloneFields(t.Fields),
				Imports: d.GetImports(), Describes: d.GetDescribes(),
				Title: t.Title, Description: t.Description, Category: t.Category, Icon: t.Icon,
				Groups: slices.Clone(t.Groups),
			}
		}),
		Issuers: convertList(m.inventory.GetIssuers(), func(d *pb.Issuer) IssuerDeclaration {
			issuer := m.issuers[d.GetId()]
			return IssuerDeclaration{
				ID: issuer.ID, Produces: issuer.Produces, Requires: convertList(d.GetRequires(), snapshotSlot),
				Parameters: cloneFields(issuer.Parameters),
				Revocation: issuer.Revocation, Interaction: slices.Clone(issuer.Interaction), SignsIn: issuer.SignsIn,
				Renews: d.GetRenews(), Revokes: d.GetRevokes(), Observes: d.GetObserves(),
				Title: issuer.Title, Description: issuer.Description, Category: issuer.Category, Icon: issuer.Icon,
			}
		}),
		Slots: convertList(m.inventory.GetSlots(), snapshotSlot),
	}
}

func snapshotSlot(s *pb.Slot) Slot {
	return Slot{
		Name: s.GetName(), Accepts: slices.Clone(s.GetAccepts()), Title: s.GetTitle(), Description: s.GetDescription(),
	}
}
