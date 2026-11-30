package credential //nolint:testpackage // Exercise the private schema resolver, wire budgets and projected validators.

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestManagerValidatesParentsFirstWithIsolatedProjections(t *testing.T) {
	const rootID, middleID, leafID = registryOwner + ".root/v2", registryOwner + ".middle/v1", registryOwner + ".leaf/v3"
	var order []string
	var rootErr error
	root := Type{ID: rootID, Extends: TypeBearer, Fields: []Field{{Name: "org", Required: true}},
		Validate: func(_ context.Context, m Material) error {
			order = append(order, "root")
			if len(m) != 2 || string(m["token"]) != "original" || string(m["org"]) != "east" {
				t.Fatal("root did not receive just its own and inherited fields")
			}
			m.Wipe()
			return rootErr
		},
	}
	middle := Type{ID: middleID, Extends: rootID, Fields: []Field{{Name: "tier"}},
		Validate: func(_ context.Context, m Material) error {
			order = append(order, "middle")
			if len(m) != 3 || string(m["tier"]) != "one" || string(m["token"]) != "original" {
				t.Fatal("middle saw subtype-only fields or a mutated parent value")
			}
			m["token"][0] = 'x'
			delete(m, "tier")
			return nil
		},
	}
	leaf := Type{ID: leafID, Extends: middleID, Fields: []Field{{Name: "audience", Secret: true, Required: true}},
		Validate: func(_ context.Context, m Material) error {
			order = append(order, "leaf")
			if len(m) != 4 || string(m["token"]) != "original" || string(m["audience"]) != "registry" {
				t.Fatal("leaf did not receive the original full material")
			}
			return nil
		},
	}
	// Forward and transitive references need no topological ordering by the author.
	m := registryManager(t, PluginOpts{Types: []Type{leaf, root, middle}})
	material := Material{
		"token": []byte("original"), "org": []byte("east"), "tier": []byte("one"), "audience": []byte("registry"),
	}
	err := m.validate(context.Background(), leafID, material)
	if err != nil || !slices.Equal(order, []string{"root", "middle", "leaf"}) {
		t.Fatal("validators did not run in base-first order")
	}
	order, rootErr = nil, ErrInvalidMaterial
	err = m.validate(context.Background(), leafID, material)
	if !errors.Is(err, rootErr) || !slices.Equal(order, []string{"root"}) {
		t.Fatal("rejected parent did not short-circuit its descendants")
	}
	order, rootErr = nil, nil
	delete(material, "audience")
	err = m.validate(context.Background(), leafID, material)
	if !errors.Is(err, ErrInvalidMaterial) || len(order) != 0 {
		t.Fatal("an author received material that did not match the effective schema")
	}
}

func TestManagerInheritedFieldCountAndConstraints(t *testing.T) {
	fields := make([]Field, cw.MaxMaterialFields)
	for i := range fields {
		fields[i] = Field{Name: "f" + strconv.Itoa(i)}
	}
	fields[0].Format = "text"
	const childID, grandchildID = registryOwner + ".child/v1", registryOwner + ".grandchild/v1"
	opts := PluginOpts{Types: []Type{
		{ID: registryType, Fields: fields, Validate: registryValidate},
		{ID: childID, Extends: registryType, Fields: []Field{{Name: "f0", Required: true, Secret: true}},
			Validate: registryValidate},
		{ID: grandchildID, Extends: childID, Validate: registryValidate},
	}}
	m := registryManager(t, opts)
	if err := m.checkMaterial(registryType, Material{}); err != nil {
		t.Fatal("child strengthened its parent in place")
	}
	if err := m.checkMaterial(grandchildID, Material{}); !errors.Is(err, ErrInvalidMaterial) {
		t.Fatal("grandchild lost an inherited required constraint")
	}
	if f := m.schemas[grandchildID].fields[0]; !f.Secret || !f.Required || f.Format != "text" {
		t.Fatal("strengthening at the field-count limit lost inherited constraints")
	}
	opts.Types[2].Fields = []Field{{Name: "f0", Required: true}}
	_, err := NewManager(registryOwner, opts)
	if err == nil || !strings.Contains(err.Error(), "types[2].fields[0].secret") {
		t.Fatal("weakened transitive field was not diagnosed")
	}
	opts.Types[2].Fields = []Field{{Name: "extra"}}
	_, err = NewManager(registryOwner, opts)
	if err == nil || !strings.Contains(err.Error(), "types[2].fields[0]: effective schema") {
		t.Fatal("combined inherited and declared field count was not bounded")
	}
}

func TestManagerMaterialChecks(t *testing.T) {
	m := registryManager(t, registryOptions())
	maxValue := make([]byte, cw.MaxMaterialBytes+1)
	tooMany := make(Material, cw.MaxMaterialFields+1)
	for i := range cw.MaxMaterialFields + 1 {
		tooMany["f"+strconv.Itoa(i)] = nil
	}
	for _, tc := range []struct {
		name string
		id   string
		data Material
		ok   bool
	}{
		{"owned type with inherited fields", registryType, Material{
			"username": {1}, "password": {2}, "host_name": {3},
		}, true},
		{"missing inherited field", registryType, Material{"username": {1}, "host_name": {3}}, false},
		{"empty required field", registryType, Material{"username": {1}, "password": {}, "host_name": {3}}, false},
		{"extra instead of required", registryType, Material{
			"username": {1}, "password": {2}, "CANARY_DO_NOT_ECHO": {3},
		}, false},
		{"unknown type", registryOther, Material{}, false},
		{"optional field omitted", TypeOAuthTokenSet, Material{"access_token": {1}, "token_type": {2}}, true},
		{"optional field present empty", TypeOAuthTokenSet, Material{
			"access_token": {1}, "token_type": {2}, "refresh_token": {},
		}, true},
		{"no implicit OAuth to bearer", TypeBearer, Material{"access_token": {1}, "token_type": {2}}, false},
		{"opaque is not wildcard", TypeOpaque, Material{"token": {1}}, false},
		{"unreferenced canonical at value limit", TypeOpaque, Opaque(maxValue[:cw.MaxMaterialBytes]), true},
		{"value exceeds limit", TypeOpaque, Opaque(maxValue), false},
		{"field count", registryType, tooMany, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := m.checkMaterial(tc.id, tc.data)
			if (err == nil) != tc.ok {
				t.Fatal("unexpected material admission")
			}
			if err != nil && (!errors.Is(err, ErrInvalidMaterial) || strings.Contains(err.Error(), "CANARY")) {
				t.Fatal("unsafe material refusal")
			}
		})
	}
}

func TestManagerMaterialAggregateWireBudget(t *testing.T) {
	const entries = cw.MaxFrameBytes / cw.MaxMaterialBytes
	fields := make([]Field, entries)
	material := make(Material, entries)
	value := make([]byte, cw.MaxMaterialBytes)
	for i := range fields {
		name := "field" + strconv.Itoa(i)
		fields[i] = Field{Name: name, Required: true}
		material[name] = value
	}
	m := registryManager(t, PluginOpts{Types: []Type{{ID: registryType, Fields: fields, Validate: registryValidate}}})
	frame := &pb.Material{Fields: material}
	last := fields[len(fields)-1].Name
	end := len(value) - (proto.Size(frame) - cw.MaxFrameBytes)
	material[last] = value[:end]
	if proto.Size(frame) != cw.MaxFrameBytes || m.checkMaterial(registryType, material) != nil {
		t.Fatal("material at the aggregate byte limit was refused")
	}
	material[last] = value[:end+1]
	if proto.Size(frame) != cw.MaxFrameBytes+1 || !errors.Is(m.checkMaterial(registryType, material), ErrInvalidMaterial) {
		t.Fatal("per-value checks did not enforce aggregate map framing")
	}
}

func TestManagerInventoryAggregateByteBudget(t *testing.T) {
	// Each slot accepts 64 distinct, maximum-length external types. All
	// strings and collections fit individually; only the frame can overflow.
	prefix := strings.Repeat("p", cw.MaxPluginIDBytes) + "." + strings.Repeat("n", cw.MaxIDBytes) + "/v"
	accepts := make([]string, cw.MaxTypes)
	for i := range accepts {
		suffix := strconv.Itoa(i + 1)
		accepts[i] = prefix + strings.Repeat("9", cw.MaxTypeIDBytes-len(prefix)-len(suffix)) + suffix
	}
	slots := make([]Slot, cw.MaxSlots)
	for i := range slots {
		slots[i] = Slot{Name: "s" + strconv.Itoa(i), Accepts: accepts}
	}
	registryManager(t, PluginOpts{Slots: slots[:len(slots)-1]})
	full := PluginOpts{Slots: slots}
	w, err := authorInventory(full)
	if err != nil || proto.Size(w) <= cw.MaxFrameBytes {
		t.Fatal("invalid aggregate byte fixture")
	}
	requireAggregateRefusal(t, full, w)
}

func TestManagerInventoryAggregateFieldBudget(t *testing.T) {
	accepts := make([]string, cw.MaxTypes)
	for i := range accepts {
		accepts[i] = "x.y/v" + strconv.Itoa(i+1)
	}
	requires := make([]Slot, cw.MaxParentLeases)
	for i := range requires {
		requires[i] = Slot{Name: "s" + strconv.Itoa(i), Accepts: accepts}
	}
	// Inventory version, plus one field for each issuer message, three
	// scalars inside it, and a slot message, name and all references per input.
	const perIssuer = 4 + cw.MaxParentLeases*(2+cw.MaxTypes)
	const atLimit = (cw.MaxFrameFields - 1) / perIssuer
	issuers := make([]Issuer, atLimit+1)
	for i := range issuers {
		issuer := registryOptions().Issuers[0]
		issuer.ID, issuer.Produces, issuer.Requires, issuer.Interaction = "i"+strconv.Itoa(i), TypeBasic, requires, nil
		issuers[i] = issuer
	}
	registryManager(t, PluginOpts{Issuers: issuers[:atLimit]})
	full := PluginOpts{Issuers: issuers}
	w, err := authorInventory(full)
	if err != nil || proto.Size(w) > cw.MaxFrameBytes {
		t.Fatal("field-count fixture also exceeded the byte budget")
	}
	requireAggregateRefusal(t, full, w)
}

func requireAggregateRefusal(t *testing.T, opts PluginOpts, w *pb.Inventory) {
	t.Helper()
	m, err := NewManager(registryOwner, opts)
	if m != nil || err == nil || !strings.Contains(err.Error(), "aggregate wire limit") {
		t.Fatal("registered an inventory exceeding the aggregate wire budget")
	}
	if m, err = managerFromInventory(registryOwner, w); m != nil || err == nil {
		t.Fatal("accepted a peer inventory exceeding the aggregate wire budget")
	}
}
