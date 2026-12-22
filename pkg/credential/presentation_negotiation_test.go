package credential //nolint:testpackage // Drives the private transport against independent wire peers.

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// predating is a plugin-side interceptor: the plugin behaves as one built before the features existed. It
// never hears them offered, so it neither names them nor acts on them, and the host's agreement is without them.
func predating(features ...protocol.Feature) grpc.UnaryServerInterceptor {
	names := offered(features)
	return func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if offer, ok := in.(*pb.Features); ok && info.FullMethod == pb.CredentialPlugin_Negotiate_FullMethodName {
			offer.Features = slices.DeleteFunc(slices.Clone(offer.Features), func(name string) bool {
				return slices.Contains(names, name)
			})
		}
		return next(ctx, in)
	}
}

// withoutOffering is what a host which predates the features offers: the current offer without them.
func withoutOffering(features ...protocol.Feature) []protocol.Feature {
	return slices.DeleteFunc(currentOffer(), func(f protocol.Feature) bool { return slices.Contains(features, f) })
}

// undeclared is the plugin's declarations without any presentation: what the author of a plugin built before
// the extension would have written.
func undeclared(opts PluginOpts) PluginOpts {
	bare := func(fields []Field) []Field {
		out := make([]Field, len(fields))
		for i, f := range fields {
			out[i] = Field{Name: f.Name, Secret: f.Secret, Required: f.Required, Format: f.Format, Multiline: f.Multiline}
		}
		return out
	}
	opts.Types = slices.Clone(opts.Types)
	for i := range opts.Types {
		opts.Types[i].Fields = bare(opts.Types[i].Fields)
		opts.Types[i].Title, opts.Types[i].Description, opts.Types[i].Category, opts.Types[i].Icon = "", "", "", ""
		opts.Types[i].Groups = nil
	}
	opts.Issuers = slices.Clone(opts.Issuers)
	for i := range opts.Issuers {
		opts.Issuers[i].Parameters = bare(opts.Issuers[i].Parameters)
		opts.Issuers[i].Title, opts.Issuers[i].Description = "", ""
		opts.Issuers[i].Category, opts.Issuers[i].Icon = "", ""
		opts.Issuers[i].Requires = slices.Clone(opts.Issuers[i].Requires)
		for j := range opts.Issuers[i].Requires {
			opts.Issuers[i].Requires[j].Title, opts.Issuers[i].Requires[j].Description = "", ""
		}
	}
	opts.Slots = slices.Clone(opts.Slots)
	for i := range opts.Slots {
		opts.Slots[i].Title, opts.Slots[i].Description = "", ""
	}
	return opts
}

// Each message of the credential wire with the highest field number a plugin built before the extension sends.
// Independent of the code which strips the extension: a field above these is the extension's, but for the
// fields of credential.prompt.v1 (promptFields).
func firstReleaseFields() map[protoreflect.FullName]protoreflect.FieldNumber {
	const pkg = "omniview.sdk.credential.v1."
	return map[protoreflect.FullName]protoreflect.FieldNumber{
		pkg + "Inventory": 4, pkg + "Type": 5, pkg + "Field": 5, pkg + "Slot": 2, pkg + "Issuer": 9,
	}
}

// promptFields are the declaration fields added after presentation that are no presentation: the sign-in of an
// issuer, which credential.prompt.v1 admits (sign_in_negotiation_test.go).
func promptFields() map[protoreflect.FullName]bool {
	return map[protoreflect.FullName]bool{"omniview.sdk.credential.v1.Issuer.signs_in": true}
}

// requireNoPresentation fails if the message, or any message in it, carries a field which only
// credential.presentation.v1 admits.
func requireNoPresentation(t *testing.T, m protoreflect.Message) {
	t.Helper()
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if highest, known := firstReleaseFields()[m.Descriptor().FullName()]; known && !promptFields()[fd.FullName()] {
			require.LessOrEqual(t, fd.Number(), highest, "%s carries a presentation field", fd.FullName())
		}
		switch {
		case fd.IsList() && fd.Message() != nil:
			for i := range v.List().Len() {
				requireNoPresentation(t, v.List().Get(i).Message())
			}
		case fd.Message() != nil && !fd.IsMap():
			requireNoPresentation(t, v.Message())
		}
		return true
	})
}

// A plugin which declares presentation describes itself in full to a host which negotiated it.
func TestPresentationReachesAHostThatNegotiatedIt(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := describedOpts(clock)
	f := newFixture(t, clock, opts, fixtureConfig{})
	agreed, err := f.client.Negotiate(t.Context(), currentOffer())
	require.NoError(t, err)
	require.Contains(t, agreed, protocol.FeaturePresentation)
	inventory, err := f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)

	want, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	require.Equal(t, want.declarations(), inventory)
	require.Equal(t, "Registry robot", inventory.Types[0].Title)
	require.Equal(t, "Region", inventory.Types[0].Fields[0].Label)
	require.Equal(t, []Choice{{Value: "reader", Label: "Reader"}, {Value: "writer", Label: "Writer"}},
		inventory.Issuers[0].Parameters[0].Choices)
	require.Equal(t, "Registry", inventory.Slots[0].Title)
}

// New plugin, old host: the host offers nothing the plugin names, the plugin loads all the same and is described
// exactly as a plugin built before the extension would be, in the bytes it sends.
func TestPresentationIsOmittedTowardAHostThatDidNotOfferIt(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := describedOpts(clock)
	f := newFixture(t, clock, opts, fixtureConfig{})
	agreed, err := f.client.Negotiate(t.Context(), withoutOffering(protocol.FeaturePresentation))
	require.NoError(t, err)
	require.NotContains(t, agreed, protocol.FeaturePresentation)
	require.Contains(t, agreed, protocol.FeatureParameters, "the rest is agreed as before")

	inventory, err := f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err, "a plugin which declares presentation loads on a host which does not read it")
	old, err := NewManager(fixtureOwner, undeclared(opts))
	require.NoError(t, err)
	require.Equal(t, old.declarations(), inventory)
	require.Equal(t, fixtureType, inventory.Types[0].ID)
	require.Len(t, inventory.Types[0].Fields, 3)
	require.Equal(t, "role", inventory.Issuers[0].Parameters[0].Name)
	require.Equal(t, "cloud", inventory.Issuers[0].Requires[0].Name)

	// The bytes are what that plugin sends: nothing in them a reader of the first release would refuse.
	wire, err := f.wire.Declarations(t.Context(), versionFrame())
	require.NoError(t, err)
	requireNoPresentation(t, wire.ProtoReflect())
	require.True(t, proto.Equal(old.inventory, wire), "the declarations are those of a plugin which declared none")
}

// Old plugin, new host: a plugin which does not know the feature names none, the host is never sent
// presentation and reads the plugin as before.
func TestAPluginWhichPredatesPresentationIsReadByAHostWhichOffersIt(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := describedOpts(clock)
	f := newFixture(t, clock, opts, fixtureConfig{interceptor: predating(protocol.FeaturePresentation)})
	agreed, err := f.client.Negotiate(t.Context(), currentOffer())
	require.NoError(t, err)
	require.NotContains(t, agreed, protocol.FeaturePresentation, "the plugin never named it")
	inventory, err := f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	old, err := NewManager(fixtureOwner, undeclared(opts))
	require.NoError(t, err)
	require.Equal(t, old.declarations(), inventory)

	// A plugin which declares none names the feature all the same and says nothing more than before.
	f = newFixture(t, clock, undeclared(opts), fixtureConfig{})
	agreed, err = f.client.Negotiate(t.Context(), currentOffer())
	require.NoError(t, err)
	require.Contains(t, agreed, protocol.FeaturePresentation)
	inventory, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	require.Equal(t, old.declarations(), inventory)
}

// A plugin which ignores its agreement and describes itself with presentation is refused by the host: it cannot
// read what it did not negotiate, and the pin is not taken.
func TestHostRefusesPresentationBeyondTheAgreement(t *testing.T) {
	clock := timeutil.NewFakeClock()
	for _, tc := range []struct {
		name  string
		apply func(*PluginOpts)
	}{
		{"a type title", func(o *PluginOpts) { o.Types[0].Title = "Robot" }},
		{"a type description", func(o *PluginOpts) { o.Types[0].Description = "A robot." }},
		{"a type category", func(o *PluginOpts) { o.Types[0].Category = CategoryLogin }},
		{"a type icon", func(o *PluginOpts) { o.Types[0].Icon = "lock" }},
		{"a group", func(o *PluginOpts) { o.Types[0].Groups = []FieldGroup{{Name: "g", Title: "G"}} }},
		{"a field label", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Label: "F"}} }},
		{"a field help", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Help: "Help"}} }},
		{"a field placeholder", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Placeholder: "x"}} }},
		{"a field default", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Default: "x"}} }},
		{"a field order", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Order: 1}} }},
		{"a field choice", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Choices: []Choice{{Value: "v", Label: "V"}}}}
		}},
		{"an issuer title", func(o *PluginOpts) { o.Issuers[0].Title = "Login" }},
		{"an issuer description", func(o *PluginOpts) { o.Issuers[0].Description = "Signs in." }},
		{"an issuer category", func(o *PluginOpts) { o.Issuers[0].Category = CategoryCloud }},
		{"an issuer icon", func(o *PluginOpts) { o.Issuers[0].Icon = "cloud" }},
		{"a parameter label", func(o *PluginOpts) { o.Issuers[0].Parameters = []Field{{Name: "p", Label: "P"}} }},
		{"an input title", func(o *PluginOpts) {
			o.Issuers[0].Requires = []Slot{{Name: "s", Accepts: []string{TypeOpaque}, Title: "S"}}
		}},
		{"an input description", func(o *PluginOpts) {
			o.Issuers[0].Requires = []Slot{{Name: "s", Accepts: []string{TypeOpaque}, Description: "S."}}
		}},
		{"a slot title", func(o *PluginOpts) { o.Slots[0].Title = "Registry" }},
		{"a slot description", func(o *PluginOpts) { o.Slots[0].Description = "The registry." }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOpts(clock)
			tc.apply(&opts)
			hostile := hostileDeclarations(t, clock, opts, nil)
			offer := withoutOffering(protocol.FeaturePresentation)
			agreed, err := hostile.client.Negotiate(t.Context(), offer)
			require.NoError(t, err)
			require.NotContains(t, agreed, protocol.FeaturePresentation)
			for range 2 { // Nothing was pinned by the first refusal.
				inventory, declErr := hostile.client.Declarations(t.Context(), fixtureOwner)
				require.Equal(t, codes.DataLoss, status.Code(declErr))
				require.Empty(t, inventory)
			}

			// The same declarations are read by a host which offered the feature.
			accepting := hostileDeclarations(t, clock, opts, nil)
			agreed, err = accepting.client.Negotiate(t.Context(), currentOffer())
			require.NoError(t, err)
			require.Contains(t, agreed, protocol.FeaturePresentation)
			_, err = accepting.client.Declarations(t.Context(), fixtureOwner)
			require.NoError(t, err)
		})
	}
}

// hostileDeclarations is a plugin which describes itself as its manager holds it, whatever it agreed to: its
// declarations are sent in full, changed by mutate when one is given.
func hostileDeclarations(
	t *testing.T, clock timeutil.Clock, opts PluginOpts, mutate func(*pb.Inventory),
) wireFixture {
	t.Helper()
	peer := uncheckedPeer(t, clock, opts)
	intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod != pb.CredentialPlugin_Declarations_FullMethodName {
			return next(ctx, in)
		}
		inventory := proto.CloneOf(peer.manager.inventory)
		if mutate != nil {
			mutate(inventory)
		}
		return inventory, nil
	}
	return newFixture(t, clock, opts, fixtureConfig{foreign: peer, interceptor: intercept})
}

// What a hostile plugin sends to a host which negotiated presentation is still checked: the right class for
// every declaration the peers refuse, and nothing is pinned.
func TestHostRefusesPresentationItCannotAdmit(t *testing.T) {
	clock := timeutil.NewFakeClock()
	for _, tc := range []struct {
		name   string
		mutate func(*pb.Inventory)
	}{
		{"a category outside the list", func(in *pb.Inventory) { in.GetTypes()[0].Category = "bogus" }},
		{"an issuer category outside the list", func(in *pb.Inventory) { in.GetIssuers()[0].Category = "aws" }},
		{"an icon which is a URL", func(in *pb.Inventory) { in.GetTypes()[0].Icon = "https://example.test/key.svg" }},
		{"an icon which is an image", func(in *pb.Inventory) { in.GetIssuers()[0].Icon = "data:image/png;base64,AAAA" }},
		{"a title with markup", func(in *pb.Inventory) { in.GetTypes()[0].Title = "<script>x</script>" }},
		{"a title with a line break", func(in *pb.Inventory) { in.GetIssuers()[0].Title = "a\nb" }},
		{"a description past its limit", func(in *pb.Inventory) { in.GetTypes()[0].Description = strings.Repeat("x", 257) }},
		{"a label past its limit", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].Label = strings.Repeat("x", 65) }},
		{"a placeholder with a control", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].Placeholder = "a\x1bb" }},
		{"a slot title with a bidirectional override", func(in *pb.Inventory) { in.GetSlots()[0].Title = "a\u202eb" }},
		{"a field in a group nobody declared", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].Group = "nowhere" }},
		{"a default outside the choices", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].DefaultValue = "elsewhere" }},
		{"a choice repeated", func(in *pb.Inventory) {
			choices := in.GetTypes()[0].GetFields()[0].GetChoices()
			choices[1].Value = choices[0].GetValue()
		}},
		{"a secret field with a default", func(in *pb.Inventory) {
			in.GetTypes()[0].GetFields()[1].DefaultValue = "x" // The secret token.
		}},
		{"a parameter in a group", func(in *pb.Inventory) { in.GetIssuers()[0].GetParameters()[0].Group = "connection" }},
		{"an order past the last", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].Order = 1001 }},
		{"a group with no title", func(in *pb.Inventory) { in.GetTypes()[0].GetGroups()[0].Title = "" }},
		{"a field after the extension's", func(in *pb.Inventory) {
			in.GetTypes()[0].ProtoReflect().SetUnknown([]byte{0xda, 0x3e, 0x01, 'x'}) // Tag 1003, a field no version defines.
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostile := hostileDeclarations(t, clock, describedOpts(clock), tc.mutate)
			agreed, err := hostile.client.Negotiate(t.Context(), currentOffer())
			require.NoError(t, err)
			require.Contains(t, agreed, protocol.FeaturePresentation)
			for range 2 {
				inventory, declErr := hostile.client.Declarations(t.Context(), fixtureOwner)
				require.Equal(t, codes.DataLoss, status.Code(declErr))
				require.Empty(t, inventory)
			}
		})
	}
	// The control: the same plugin, unchanged, is read.
	hostile := hostileDeclarations(t, clock, describedOpts(clock), nil)
	_, err := hostile.client.Negotiate(t.Context(), currentOffer())
	require.NoError(t, err)
	_, err = hostile.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
}

// An extension a plugin advertises must follow from what it declares, as a role must; presentation follows from every
// declaration, so a plugin which declares anything may name it.
func TestAPluginMayNamePresentationWhateverItDeclares(t *testing.T) {
	clock := timeutil.NewFakeClock()
	consumer := PluginOpts{Slots: []Slot{{Name: "registry", Accepts: []string{TypeBearer}}}}
	advertised := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureSlots, protocol.FeatureHostCallback,
		protocol.FeaturePresentation}
	probe := negotiationProbe{reply: &pb.Features{Version: contract.CredentialWire, Features: offered(advertised)}}
	probe.replace.Store(true)
	f := newFixture(t, clock, consumer, fixtureConfig{foreign: uncheckedPeer(t, clock, consumer),
		interceptor: probe.intercept})
	agreed, err := f.client.Negotiate(t.Context(), advertised)
	require.NoError(t, err)
	require.Contains(t, agreed, protocol.FeaturePresentation)
	_, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
}

// The strip and the test for presentation read every field of the extension: a field added to these messages
// later is found missing here, not in a host which was sent it unasked. Each field is set on its own message,
// by reflection, so that neither function is its own oracle.
func TestPresentationHandlingCoversEveryFieldOfTheExtension(t *testing.T) {
	type target struct {
		name  string
		build func() (*pb.Inventory, protoreflect.Message)
	}
	field := func(carry func(*pb.Field) *pb.Inventory) func() (*pb.Inventory, protoreflect.Message) {
		return func() (*pb.Inventory, protoreflect.Message) {
			f := &pb.Field{Name: "f"}
			return carry(f), f.ProtoReflect()
		}
	}
	targets := []target{
		{"type", func() (*pb.Inventory, protoreflect.Message) {
			d := &pb.Type{Id: "registry.t/v1"}
			return &pb.Inventory{Types: []*pb.Type{d}}, d.ProtoReflect()
		}},
		{"type field", field(func(f *pb.Field) *pb.Inventory {
			return &pb.Inventory{Types: []*pb.Type{{Id: "registry.t/v1", Fields: []*pb.Field{f}}}}
		})},
		{"issuer", func() (*pb.Inventory, protoreflect.Message) {
			d := &pb.Issuer{Id: "login"}
			return &pb.Inventory{Issuers: []*pb.Issuer{d}}, d.ProtoReflect()
		}},
		{"issuer parameter", field(func(f *pb.Field) *pb.Inventory {
			return &pb.Inventory{Issuers: []*pb.Issuer{{Id: "login", Parameters: []*pb.Field{f}}}}
		})},
		{"issuer input", func() (*pb.Inventory, protoreflect.Message) {
			s := &pb.Slot{Name: "input"}
			return &pb.Inventory{Issuers: []*pb.Issuer{{Id: "login", Requires: []*pb.Slot{s}}}}, s.ProtoReflect()
		}},
		{"slot", func() (*pb.Inventory, protoreflect.Message) {
			s := &pb.Slot{Name: "slot"}
			return &pb.Inventory{Slots: []*pb.Slot{s}}, s.ProtoReflect()
		}},
	}
	for _, tc := range targets {
		_, probe := tc.build()
		highest, known := firstReleaseFields()[probe.Descriptor().FullName()]
		require.True(t, known, tc.name)
		fields := probe.Descriptor().Fields()
		found := 0
		for i := range fields.Len() {
			fd := fields.Get(i)
			if fd.Number() <= highest || promptFields()[fd.FullName()] {
				continue
			}
			found++
			t.Run(tc.name+"/"+string(fd.Name()), func(t *testing.T) {
				inventory, message := tc.build()
				switch {
				case fd.IsList():
					list := message.Mutable(fd).List()
					list.Append(list.NewElement())
				case fd.Kind() == protoreflect.StringKind:
					message.Set(fd, protoreflect.ValueOfString("x"))
				case fd.Kind() == protoreflect.BoolKind:
					message.Set(fd, protoreflect.ValueOfBool(true))
				case fd.Kind() == protoreflect.Uint32Kind:
					message.Set(fd, protoreflect.ValueOfUint32(1))
				default:
					t.Fatalf("no way to populate %s: extend this test", fd.FullName())
				}
				require.True(t, inventoryPresents(inventory), "the field is presentation and is not noticed")
				stripped := withoutPresentation(inventory)
				require.False(t, inventoryPresents(stripped))
				requireNoPresentation(t, stripped.ProtoReflect())
				require.True(t, inventoryPresents(inventory), "the strip works on a copy")
			})
		}
		require.NotZero(t, found, tc.name)
	}
}
