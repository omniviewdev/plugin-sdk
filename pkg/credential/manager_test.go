package credential //nolint:testpackage // Verify the private host registry and declaration snapshots.

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

const (
	registryOwner = "Acme.Vault"
	registryType  = "Acme.Vault.robot/v2"
	registryOther = "other.identity/v1"
)

func registryValidate(context.Context, Material) error { return nil }

func registryOptions() PluginOpts {
	metadata := Metadata{Type: registryType, IdentityLabel: "Registry robot"}
	return PluginOpts{
		Types: []Type{{ID: registryType, Extends: TypeBasic,
			Fields:   []Field{{Name: "host_name", Required: true, Format: "hostname"}},
			Validate: registryValidate,
			Describe: func(context.Context, Material) (Metadata, error) { return metadata, nil },
			Import:   func(context.Context, ImportRequest) (ImportResult, error) { return ImportResult{}, ErrInvalidMaterial },
		}},
		Issuers: []Issuer{{ID: "session", Produces: registryType, Revocation: TTLBound,
			Requires: []Slot{{Name: "api", Accepts: []string{registryOther}}}, Interaction: []PromptKind{KindDeviceCode},
			Discover: OneCandidate("robot", metadata),
			Issue:    func(context.Context, IssueRequest) (IssueResult, error) { return nil, ErrInteractionRequired },
		}},
		Slots: []Slot{{Name: "api", Accepts: []string{TypeBearer, registryOther}}},
	}
}

func registryManager(t *testing.T, opts PluginOpts) *Manager {
	t.Helper()
	m, err := NewManager(registryOwner, opts)
	if err != nil {
		t.Fatalf("unexpected registration refusal: %v", err)
	}
	return m
}

func TestManagerRegistrationRefusals(t *testing.T) {
	const canary = "CANARY_DO_NOT_ECHO"
	for _, tc := range []struct {
		name string
		edit func(*PluginOpts)
		path string
	}{
		{"no roles", func(o *PluginOpts) { *o = PluginOpts{} }, "at least one"},
		{"too many types", func(o *PluginOpts) { o.Types = make([]Type, cw.MaxTypes+1) }, "types: too many"},
		{"too many issuers", func(o *PluginOpts) { o.Issuers = make([]Issuer, cw.MaxIssuers+1) }, "issuers: too many"},
		{"too many slots", func(o *PluginOpts) { o.Slots = make([]Slot, cw.MaxSlots+1) }, "slots: too many"},
		{"duplicate type", func(o *PluginOpts) { o.Types = append(o.Types, o.Types[0]) }, "types[1].id: duplicate"},
		{"duplicate issuer", func(o *PluginOpts) { o.Issuers = append(o.Issuers, o.Issuers[0]) }, "issuers[1].id: duplicate"},
		{"duplicate consumer slot", func(o *PluginOpts) {
			o.Slots = append(o.Slots, o.Slots[0])
		}, "slots[1].name: duplicate"},
		{"missing validator", func(o *PluginOpts) { o.Types[0].Validate = nil }, "types[0].validate"},
		{"missing discovery", func(o *PluginOpts) { o.Issuers[0].Discover = nil }, "issuers[0].discover"},
		{"missing issue", func(o *PluginOpts) { o.Issuers[0].Issue = nil }, "issuers[0].issue"},
		{"nonexact declaration", func(o *PluginOpts) { o.Types[0].ID = registryOwner + ".robot/v01" }, "types[0].id"},
		{"invalid local type name", func(o *PluginOpts) {
			o.Types[0].ID = registryOwner + "." + canary + "/v1"
		}, "types[0].id"},
		{"impersonated core", func(o *PluginOpts) { o.Types[0].ID = TypeBearer }, "types[0].id"},
		{"foreign owner", func(o *PluginOpts) { o.Types[0].ID = canary + ".robot/v1" }, "types[0].id: namespace"},
		{"dotted namespace prefix", func(o *PluginOpts) {
			o.Types[0].ID = registryOwner + ".nested.robot/v1"
		}, "types[0].id: namespace"},
		{"wrong owner case", func(o *PluginOpts) { o.Types[0].ID = strings.ToLower(registryType) }, "types[0].id: namespace"},
		{"unknown core base", func(o *PluginOpts) { o.Types[0].Extends = "core.extra/v1" }, "types[0].extends"},
		{"wrong core version", func(o *PluginOpts) { o.Types[0].Extends = "core.basic/v2" }, "types[0].extends"},
		{"nonexact base", func(o *PluginOpts) { o.Types[0].Extends = registryOwner + ".robot" }, "types[0].extends"},
		{"missing local base", func(o *PluginOpts) { o.Types[0].Extends = registryOwner + ".robot/v1" }, "types[0].extends"},
		{"external base", func(o *PluginOpts) { o.Types[0].Extends = registryOther }, "types[0].extends"},
		{"self cycle", func(o *PluginOpts) { o.Types[0].Extends = registryType }, "extends: inheritance cycle"},
		{"mutual cycle", func(o *PluginOpts) {
			o.Types[0].Extends = registryOwner + ".parent/v1"
			o.Types = append(o.Types, Type{ID: o.Types[0].Extends, Extends: registryType, Validate: registryValidate})
		}, "extends: inheritance cycle"},
		{"duplicate field", func(o *PluginOpts) {
			typ := &o.Types[0]
			typ.Fields = append(typ.Fields, typ.Fields[0])
		}, "types[0].fields[1].name: duplicate"},
		{"field syntax", func(o *PluginOpts) { o.Types[0].Fields[0].Name = canary }, "types[0].fields[0].name"},
		{"field length", func(o *PluginOpts) {
			o.Types[0].Fields[0].Name = strings.Repeat("a", cw.MaxIDBytes+1)
		}, "types[0].fields[0].name"},
		{"format length", func(o *PluginOpts) {
			o.Types[0].Fields[0].Format = strings.Repeat("f", cw.MaxIDBytes+1)
		}, "types[0].fields[0].format"},
		{"format control", func(o *PluginOpts) { o.Types[0].Fields[0].Format = canary + "\n" }, "types[0].fields[0].format"},
		{"format UTF-8", func(o *PluginOpts) { o.Types[0].Fields[0].Format = "\xff" }, "types[0].fields[0].format"},
		{"too many own fields", func(o *PluginOpts) {
			o.Types[0].Fields = make([]Field, cw.MaxMaterialFields+1)
		}, "types[0].fields: too many"},
		{"weakens secret", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "password", Required: true}}
		}, "types[0].fields[0].secret"},
		{"weakens required", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "password", Secret: true}}
		}, "types[0].fields[0].required"},
		{"conflicting format", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "username", Required: true, Format: "bytes"}}
		}, "types[0].fields[0].format"},
		{"bad issuer ID", func(o *PluginOpts) { o.Issuers[0].ID = canary }, "issuers[0].id"},
		{"nonexact product", func(o *PluginOpts) {
			o.Issuers[0].Produces = registryOwner + ".robot/v*"
		}, "issuers[0].produces"},
		{"undeclared product", func(o *PluginOpts) {
			o.Issuers[0].Produces = registryOwner + ".other/v2"
		}, "issuers[0].produces"},
		{"foreign product", func(o *PluginOpts) { o.Issuers[0].Produces = registryOther }, "issuers[0].produces"},
		{"unknown core product", func(o *PluginOpts) { o.Issuers[0].Produces = "core.password/v1" }, "issuers[0].produces"},
		{"bad revocation", func(o *PluginOpts) { o.Issuers[0].Revocation = canary }, "issuers[0].revocation"},
		{"missing revocation", func(o *PluginOpts) { o.Issuers[0].Revocation = "" }, "issuers[0].revocation"},
		{"explicit without revoke", func(o *PluginOpts) { o.Issuers[0].Revocation = Explicit }, "issuers[0].revoke"},
		{"verified without revoke", func(o *PluginOpts) {
			o.Issuers[0].Revocation, o.Issuers[0].Observe = Verified, registryObserve
		}, "issuers[0].revoke"},
		{"verified without observe", func(o *PluginOpts) {
			o.Issuers[0].Revocation, o.Issuers[0].Revoke = Verified, registryObserve
		}, "issuers[0].observe"},
		{"duplicate prompt kind", func(o *PluginOpts) {
			o.Issuers[0].Interaction = []PromptKind{KindDeviceCode, KindDeviceCode}
		}, "issuers[0].interaction[1]"},
		{"bad prompt kind", func(o *PluginOpts) { o.Issuers[0].Interaction[0] = canary }, "issuers[0].interaction[0]"},
		{"too many kinds", func(o *PluginOpts) {
			o.Issuers[0].Interaction = make([]PromptKind, cw.MaxPromptKinds+1)
		}, "issuers[0].interaction: too many"},
		{"too many inputs", func(o *PluginOpts) {
			o.Issuers[0].Requires = make([]Slot, cw.MaxParentLeases+1)
		}, "issuers[0].requires: too many"},
		{"duplicate input", func(o *PluginOpts) {
			issuer := &o.Issuers[0]
			issuer.Requires = append(issuer.Requires, issuer.Requires[0])
		}, "issuers[0].requires[1].name: duplicate"},
		{"bad input name", func(o *PluginOpts) {
			o.Issuers[0].Requires[0].Name = "other_slot"
		}, "issuers[0].requires[0].name"},
		{"bad consumer name", func(o *PluginOpts) { o.Slots[0].Name = "-api" }, "slots[0].name"},
		{"no accepted types", func(o *PluginOpts) { o.Slots[0].Accepts = nil }, "slots[0].accepts"},
		{"too many accepted types", func(o *PluginOpts) {
			o.Slots[0].Accepts = make([]string, cw.MaxTypes+1)
		}, "slots[0].accepts"},
		{"nonexact accepted type", func(o *PluginOpts) { o.Slots[0].Accepts[1] = "core.*" }, "slots[0].accepts[1]"},
		{"duplicate accepted types", func(o *PluginOpts) {
			o.Slots[0].Accepts[1] = o.Slots[0].Accepts[0]
		}, "slots[0].accepts[1]: duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := registryOptions()
			tc.edit(&opts)
			m, err := NewManager(registryOwner, opts)
			if m != nil || err == nil || !strings.Contains(err.Error(), tc.path) || strings.Contains(err.Error(), canary) {
				t.Fatalf("expected safe refusal identifying %s, got %v", tc.path, err)
			}
		})
	}
}

func registryObserve(context.Context, LeaseOperation) (Observation, error) {
	return Observation{}, context.Canceled
}

func TestManagerRequiresInstalledOwner(t *testing.T) {
	// Even issuer-only and slot-only declarations need a host-supplied identity.
	opts := PluginOpts{Slots: []Slot{{Name: "api", Accepts: []string{TypeBearer}}}}
	inventory := registryManager(t, opts).inventory
	for _, owner := range []string{"", "lPt9.suffix", "../plugin", strings.Repeat("p", cw.MaxPluginIDBytes+1)} {
		if m, err := NewManager(owner, opts); m != nil || err == nil {
			t.Fatal("registered an invalid installed owner")
		}
		if m, err := managerFromInventory(owner, inventory); m != nil || err == nil {
			t.Fatal("accepted inventory without a valid known owner")
		}
	}
}

func TestManagerFeaturesMatchDeclarations(t *testing.T) {
	for mask := 1; mask < 8; mask++ {
		opts := registryOptions()
		opts.Issuers[0].Produces = TypeBasic
		want := []protocol.Feature{protocol.FeatureHostCallback}
		if mask&1 == 0 {
			opts.Issuers = nil
		} else {
			want = append(want, protocol.FeatureIssuers)
		}
		want = append(want, protocol.FeatureMaterial)
		if len(opts.Issuers) != 0 {
			want = append(want, protocol.FeaturePrompt)
		}
		if mask&2 == 0 {
			opts.Slots = nil
		} else {
			want = append(want, protocol.FeatureSlots)
		}
		if mask&4 == 0 {
			opts.Types = nil
		} else {
			want = append(want, protocol.FeatureTypes)
		}
		m := registryManager(t, opts)
		if !slices.Equal(m.features, want) || m.typeDeclaration(TypeBasic) != nil {
			t.Fatalf("wrong advertised features or canonical declaration for role set %d", mask)
		}
	}
}

func TestManagerSnapshotsDeclarationsAndFlags(t *testing.T) {
	opts := registryOptions()
	opts.Issuers[0].Revocation = Verified
	opts.Issuers[0].Revoke, opts.Issuers[0].Observe = registryObserve, registryObserve
	opts.Issuers[0].Renew = func(context.Context, LeaseOperation) (IssueResult, error) {
		return nil, ErrInteractionRequired
	}
	m := registryManager(t, opts)
	wire := proto.CloneOf(m.inventory)
	host, err := managerFromInventory(registryOwner, wire)
	if err != nil {
		t.Fatal(err)
	}
	before := m.declarations()
	if d := before.Types[0]; !d.Imports || !d.Describes || len(d.Fields) != 1 {
		t.Fatal("type flags or declared-only fields missing")
	}
	if d := before.Issuers[0]; !d.Renews || !d.Revokes || !d.Observes || d.Revocation != Verified {
		t.Fatal("issuer flags missing")
	}
	if d := host.types[registryType]; d.Validate != nil || d.Import != nil || d.Describe != nil {
		t.Fatal("host fabricated type callbacks")
	}
	hostIssuer := host.issuers["session"]
	if hostIssuer.Discover != nil || hostIssuer.Issue != nil || hostIssuer.Renew != nil ||
		hostIssuer.Revoke != nil || hostIssuer.Observe != nil {
		t.Fatal("host fabricated issuer callbacks")
	}
	// Source opts, peer messages, and every public snapshot are independent.
	opts.Types[0].Fields[0].Name, opts.Issuers[0].Requires[0].Accepts[0] = "changed", TypeOpaque
	opts.Types[0].Validate, opts.Issuers[0].Renew = nil, nil
	opts.Slots[0].Accepts[0], opts.Issuers[0].Interaction[0] = TypeOpaque, KindOpenURL
	wire.Types[0].Fields[0].Required, *wire.Types[0].Extends, wire.Types[0].Imports = false, TypeOpaque, false
	wireIssuer := wire.GetIssuers()[0]
	wireIssuer.Renews = false
	wireIssuer.GetRequires()[0].Accepts[0] = TypeOpaque
	wireIssuer.InteractionKinds[0] = string(KindOpenURL)
	wire.Slots[0].Accepts[0] = TypeOpaque
	for _, snapshot := range []*Manager{m, host} {
		out := snapshot.declarations()
		out.Types[0].ID, out.Types[0].Fields[0].Name = "changed", "changed"
		out.Issuers[0].Requires[0].Name, out.Issuers[0].Requires[0].Accepts[0] = "changed", TypeOpaque
		out.Issuers[0].Interaction[0], out.Slots[0].Accepts[0] = KindFormMFA, TypeOpaque
		if !reflect.DeepEqual(snapshot.declarations(), before) {
			t.Fatal("external mutation changed the registered inventory")
		}
		if !snapshot.issuerDeclaration("session").GetRenews() || !snapshot.typeDeclaration(registryType).GetImports() {
			t.Fatal("lookups lost advertised flags")
		}
	}
	if m.types[registryType].Validate == nil || m.issuers["session"].Renew == nil {
		t.Fatal("changing source options replaced registered callbacks")
	}
}

func TestManagerOptionalOperationsFollowActualCallbacks(t *testing.T) {
	opts := registryOptions()
	opts.Types[0].Import, opts.Types[0].Describe = nil, nil
	m := registryManager(t, opts)
	i, typ := m.issuerDeclaration("session"), m.typeDeclaration(registryType)
	if i.GetRenews() || i.GetRevokes() || i.GetObserves() || typ.GetImports() || typ.GetDescribes() {
		t.Fatal("an absent optional operation was advertised")
	}
	// Slice 1 requires operations for stronger classes; it does not prohibit
	// additional implemented operations on a TTL-bound or explicit issuer.
	opts.Issuers[0].Revoke, opts.Issuers[0].Observe = registryObserve, registryObserve
	for _, class := range []RevocationClass{TTLBound, Explicit, Verified} {
		opts.Issuers[0].Revocation = class
		withOperations := registryManager(t, opts).issuerDeclaration("session")
		if withOperations.GetRenews() || !withOperations.GetRevokes() || !withOperations.GetObserves() {
			t.Fatal("optional flags did not reflect only the actual implementations")
		}
	}
}

func TestManagerRejectsHostileInventories(t *testing.T) {
	w := registryManager(t, registryOptions()).inventory
	if m, err := managerFromInventory(registryOwner, nil); m != nil || err == nil {
		t.Fatal("admitted a nil inventory")
	}
	for _, tc := range []struct {
		name string
		edit func(*pb.Inventory)
	}{
		{"version", func(w *pb.Inventory) { w.Version++ }},
		{"no roles", func(w *pb.Inventory) { w.Types, w.Issuers, w.Slots = nil, nil, nil }},
		{"nil type", func(w *pb.Inventory) { w.Types[0] = nil }},
		{"nil issuer", func(w *pb.Inventory) { w.Issuers[0] = nil }},
		{"nil field", func(w *pb.Inventory) { w.Types[0].Fields[0] = nil }},
		{"nil input", func(w *pb.Inventory) { w.Issuers[0].Requires[0] = nil }},
		{"mixed owners", func(w *pb.Inventory) { w.Types = append(w.Types, &pb.Type{Id: registryOther}) }},
		{"unknown base", func(w *pb.Inventory) { w.Types[0].Extends = proto.String(registryOther) }},
		{"explicit empty base", func(w *pb.Inventory) { w.Types[0].Extends = proto.String("") }},
		{"cycle", func(w *pb.Inventory) { w.Types[0].Extends = proto.String(registryType) }},
		{"weakened constraint", func(w *pb.Inventory) {
			w.Types[0].Fields = append(w.Types[0].Fields, &pb.Field{Name: "password", Required: true})
		}},
		{"unknown product", func(w *pb.Inventory) { w.Issuers[0].Produces = registryOther }},
		{"verified without observe", func(w *pb.Inventory) {
			issuer := w.GetIssuers()[0]
			issuer.RevocationClass, issuer.Revokes = string(Verified), true
		}},
		{"unknown tag", func(w *pb.Inventory) { w.GetSlots()[0].ProtoReflect().SetUnknown([]byte{0x78, 1}) }},
		{"unparsed known operation flag", func(w *pb.Inventory) {
			// The generated getter still says false, but a remarshal would
			// carry the otherwise valid renews=true field.
			w.GetIssuers()[0].ProtoReflect().SetUnknown([]byte{0x30, 1})
		}},
		{"excessive accepts", func(w *pb.Inventory) { w.Issuers[0].Requires[0].Accepts = make([]string, cw.MaxTypes+1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := proto.CloneOf(w)
			tc.edit(v)
			if m, err := managerFromInventory(registryOwner, v); m != nil || err == nil {
				t.Fatal("admitted a malformed peer declaration")
			}
		})
	}
	if m, err := managerFromInventory("Other.Vault", w); m != nil || err == nil {
		t.Fatal("accepted a declaration for another installed plugin")
	}
}
