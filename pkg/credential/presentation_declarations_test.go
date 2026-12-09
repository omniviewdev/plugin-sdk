package credential //nolint:testpackage // Exercises declaration checks and effective schemas which are not exported.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// describedOpts is testOpts with presentation wherever it applies: the type and its fields, groups and choices,
// the issuer with a parameter and an input, and the consumer slot.
func describedOpts(clock timeutil.Clock) PluginOpts {
	opts := testOpts(clock)
	opts.Types[0].Title = "Registry robot"
	opts.Types[0].Description = "A robot account of the registry."
	opts.Types[0].Category = CategorySourceControl
	opts.Types[0].Icon = "git-branch"
	opts.Types[0].Groups = []FieldGroup{
		{Name: "connection", Title: "Connection"}, {Name: "advanced", Title: "Advanced", Collapsed: true},
	}
	opts.Types[0].Fields = []Field{
		{
			Name: "region", Format: FormatAWSRegion, Label: "Region", Help: "Where the registry runs.",
			Placeholder: "us-east-1", Group: "connection", Default: "us-east-1", Order: 1,
			Choices: []Choice{{Value: "us-east-1", Label: "US East"}, {Value: "eu-west-1", Label: "EU West"}},
		},
		{Name: "token", Secret: true, Required: true, Label: "Access token", Group: "connection", Order: 2},
		{Name: "note", Multiline: true, Label: "Note", Group: "advanced"},
	}
	opts.Issuers[0].Title = "Registry login"
	opts.Issuers[0].Description = "Signs in to the registry."
	opts.Issuers[0].Category = CategorySourceControl
	opts.Issuers[0].Icon = "key-round"
	opts.Issuers[0].Parameters = []Field{
		{
			Name: "role", Required: true, Label: "Role", Help: "What the login may do.", Placeholder: "reader", Order: 1,
			Choices: []Choice{{Value: "reader", Label: "Reader"}, {Value: "writer", Label: "Writer"}},
		},
		{Name: "namespace", Label: "Namespace", Default: "default"},
	}
	opts.Issuers[0].Requires = []Slot{{
		Name: "cloud", Accepts: []string{TypeOpaque}, Title: "Cloud credentials", Description: "Signs the login in.",
	}}
	opts.Slots[0].Title = "Registry"
	opts.Slots[0].Description = "The registry which is signed in to."
	return opts
}

func TestPresentationIsDeclaredAndReturned(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := describedOpts(clock)
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	require.True(t, m.presents)

	got := m.declarations()
	require.Equal(t, TypeDeclaration{
		ID: fixtureType, Extends: TypeBearer, Imports: true, Describes: true,
		Fields: opts.Types[0].Fields, Title: "Registry robot", Description: "A robot account of the registry.",
		Category: CategorySourceControl, Icon: "git-branch", Groups: opts.Types[0].Groups,
	}, got.Types[0])
	require.Equal(t, opts.Issuers[0].Parameters, got.Issuers[0].Parameters)
	require.Equal(t, opts.Issuers[0].Requires, got.Issuers[0].Requires)
	require.Equal(t, "Registry login", got.Issuers[0].Title)
	require.Equal(t, "Signs in to the registry.", got.Issuers[0].Description)
	require.Equal(t, CategorySourceControl, got.Issuers[0].Category)
	require.Equal(t, "key-round", got.Issuers[0].Icon)
	require.Equal(t, opts.Slots, got.Slots)

	// Toward a peer which did not negotiate the extension the same declarations are told without it.
	require.True(t, inventoryPresents(m.inventory))
	require.False(t, inventoryPresents(m.plain))
	require.Equal(t, fixtureType, m.plain.GetTypes()[0].GetId())
	require.Len(t, m.plain.GetTypes()[0].GetFields(), 3, "the fields stay: only their presentation goes")
}

func TestDeclarationsWithoutPresentationPresentNothing(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m, err := NewManager(fixtureOwner, testOpts(clock))
	require.NoError(t, err)
	require.False(t, m.presents)
	require.Same(t, m.inventory, m.plain, "nothing to strip: no second copy")
}

func TestPresentationSnapshotsAreDetached(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := describedOpts(clock)
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	want := m.declarations()

	// The caller's own slices, after registration, and a returned copy do not change what the next one holds.
	opts.Types[0].Fields[0].Choices[0].Label = "changed"
	opts.Types[0].Groups[0].Title = "changed"
	opts.Issuers[0].Parameters[0].Choices[0].Value = "changed"
	opts.Slots[0].Title = "changed"
	first := m.declarations()
	first.Types[0].Fields[0].Choices[0].Label = "mutated"
	first.Types[0].Groups[0].Title = "mutated"
	first.Issuers[0].Parameters[0].Choices[0].Value = "mutated"
	first.Issuers[0].Requires[0].Title = "mutated"
	first.Slots[0].Title = "mutated"
	require.Equal(t, want, m.declarations())
}

// A declaration at each limit is admitted and one beyond it is refused, by registration and by a host which
// reads the same declarations; the diagnostic names the member and never quotes its text.
func TestPresentationDeclarationLimits(t *testing.T) {
	clock := timeutil.NewFakeClock()
	long := func(n int) string { return strings.Repeat("x", n) }
	choices := func(n int) []Choice {
		out := make([]Choice, n)
		for i := range out {
			out[i] = Choice{Value: strings.Repeat("v", i+1), Label: "Choice"}
		}
		return out
	}
	groups := func(n int) []FieldGroup {
		out := make([]FieldGroup, n)
		for i := range out {
			out[i] = FieldGroup{Name: strings.Repeat("g", i+1), Title: "Group"}
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		apply  func(*PluginOpts, int)
		limit  int
		member string // Where a refusal says it is.
	}{
		{"type title", func(o *PluginOpts, n int) { o.Types[0].Title = long(n) }, 64, "types[0].title"},
		{"type description", func(o *PluginOpts, n int) { o.Types[0].Description = long(n) }, 256, "types[0].description"},
		{"type icon", func(o *PluginOpts, n int) { o.Types[0].Icon = long(n) }, 32, "types[0].icon"},
		{"type groups", func(o *PluginOpts, n int) { o.Types[0].Groups = groups(n) }, 8, "types[0].groups"},
		{"group name", func(o *PluginOpts, n int) { o.Types[0].Groups = []FieldGroup{{Name: long(n), Title: "G"}} }, 64,
			"types[0].groups[0].name"},
		{"group title", func(o *PluginOpts, n int) { o.Types[0].Groups = []FieldGroup{{Name: "g", Title: long(n)}} }, 64,
			"types[0].groups[0].title"},
		{"field label", func(o *PluginOpts, n int) { o.Types[0].Fields = []Field{{Name: "f", Label: long(n)}} }, 64,
			"types[0].fields[0].label"},
		{"field help", func(o *PluginOpts, n int) { o.Types[0].Fields = []Field{{Name: "f", Help: long(n)}} }, 256,
			"types[0].fields[0].help"},
		{"field placeholder", func(o *PluginOpts, n int) { o.Types[0].Fields = []Field{{Name: "f", Placeholder: long(n)}} }, 128,
			"types[0].fields[0].placeholder"},
		{"field default", func(o *PluginOpts, n int) { o.Types[0].Fields = []Field{{Name: "f", Default: long(n)}} }, 256,
			"types[0].fields[0].default"},
		{"field group name", func(o *PluginOpts, n int) {
			o.Types[0].Groups = []FieldGroup{{Name: long(n), Title: "G"}}
			o.Types[0].Fields = []Field{{Name: "f", Group: long(n)}}
		}, 64, "types[0].groups[0].name"},
		{"field choices", func(o *PluginOpts, n int) { o.Types[0].Fields = []Field{{Name: "f", Choices: choices(n)}} }, 32,
			"types[0].fields[0].choices"},
		{"choice value", func(o *PluginOpts, n int) {
			o.Types[0].Fields = []Field{{Name: "f", Choices: []Choice{{Value: long(n), Label: "L"}}}}
		}, 128, "types[0].fields[0].choices[0].value"},
		{"choice label", func(o *PluginOpts, n int) {
			o.Types[0].Fields = []Field{{Name: "f", Choices: []Choice{{Value: "v", Label: long(n)}}}}
		}, 64, "types[0].fields[0].choices[0].label"},
		{"issuer title", func(o *PluginOpts, n int) { o.Issuers[0].Title = long(n) }, 64, "issuers[0].title"},
		{"issuer description", func(o *PluginOpts, n int) { o.Issuers[0].Description = long(n) }, 256, "issuers[0].description"},
		{"issuer icon", func(o *PluginOpts, n int) { o.Issuers[0].Icon = long(n) }, 32, "issuers[0].icon"},
		{"parameter label", func(o *PluginOpts, n int) { o.Issuers[0].Parameters = []Field{{Name: "p", Label: long(n)}} }, 64,
			"issuers[0].parameters[0].label"},
		{"parameter choices", func(o *PluginOpts, n int) { o.Issuers[0].Parameters = []Field{{Name: "p", Choices: choices(n)}} }, 32,
			"issuers[0].parameters[0].choices"},
		{"input title", func(o *PluginOpts, n int) {
			o.Issuers[0].Requires = []Slot{{Name: "s", Accepts: []string{TypeOpaque}, Title: long(n)}}
		}, 64, "issuers[0].requires[0].title"},
		{"input description", func(o *PluginOpts, n int) {
			o.Issuers[0].Requires = []Slot{{Name: "s", Accepts: []string{TypeOpaque}, Description: long(n)}}
		}, 256, "issuers[0].requires[0].description"},
		{"slot title", func(o *PluginOpts, n int) { o.Slots[0].Title = long(n) }, 64, "slots[0].title"},
		{"slot description", func(o *PluginOpts, n int) { o.Slots[0].Description = long(n) }, 256, "slots[0].description"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOpts(clock)
			tc.apply(&opts, tc.limit)
			_, err := NewManager(fixtureOwner, opts)
			require.NoError(t, err, "the limit itself is admitted")

			opts = testOpts(clock)
			tc.apply(&opts, tc.limit+1)
			_, err = NewManager(fixtureOwner, opts)
			require.ErrorContains(t, err, tc.member)
			require.NotContains(t, err.Error(), "xxx", "a diagnostic never quotes a declaration")
			require.NotContains(t, err.Error(), "vvv")
			require.NotContains(t, err.Error(), "ggg")
		})
	}
}

func TestPresentationDeclarationsRefused(t *testing.T) {
	clock := timeutil.NewFakeClock()
	for _, tc := range []struct {
		name   string
		apply  func(*PluginOpts)
		member string
	}{
		{"type category outside the list", func(o *PluginOpts) { o.Types[0].Category = "bogus" }, "types[0].category"},
		{"type category in another case", func(o *PluginOpts) { o.Types[0].Category = "Token" }, "types[0].category"},
		{"issuer category outside the list", func(o *PluginOpts) { o.Issuers[0].Category = "git" }, "issuers[0].category"},
		{"type icon is a URL", func(o *PluginOpts) { o.Types[0].Icon = "https://example.test/key.svg" }, "types[0].icon"},
		{"type icon is a data URL", func(o *PluginOpts) { o.Types[0].Icon = "data:image/svg+xml,<svg/>" }, "types[0].icon"},
		{"type icon is a path", func(o *PluginOpts) { o.Types[0].Icon = "../key" }, "types[0].icon"},
		{"type icon is not lowercase", func(o *PluginOpts) { o.Types[0].Icon = "KeyRound" }, "types[0].icon"},
		{"issuer icon is a URL", func(o *PluginOpts) { o.Issuers[0].Icon = "//example.test/key" }, "issuers[0].icon"},
		{"title with a line break", func(o *PluginOpts) { o.Types[0].Title = "two\nlines" }, "types[0].title"},
		{"title with markup", func(o *PluginOpts) { o.Types[0].Title = "<b>bold</b>" }, "types[0].title"},
		{"title with padding", func(o *PluginOpts) { o.Types[0].Title = " padded" }, "types[0].title"},
		{"title with a bidirectional override", func(o *PluginOpts) { o.Types[0].Title = "ab\u202ecd" }, "types[0].title"},
		{"description with markup", func(o *PluginOpts) { o.Types[0].Description = "see <a href=x>x</a>" }, "types[0].description"},
		{"issuer title with a tab", func(o *PluginOpts) { o.Issuers[0].Title = "a\tb" }, "issuers[0].title"},
		{"slot title with markup", func(o *PluginOpts) { o.Slots[0].Title = "<i>x</i>" }, "slots[0].title"},
		{"slot description with a line break", func(o *PluginOpts) { o.Slots[0].Description = "a\nb" }, "slots[0].description"},
		{"input description with markup", func(o *PluginOpts) {
			o.Issuers[0].Requires = []Slot{{Name: "s", Accepts: []string{TypeOpaque}, Description: ">"}}
		}, "issuers[0].requires[0].description"},
		{"field label with markup", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Label: "<x>"}} },
			"types[0].fields[0].label"},
		{"field help with a line break", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Help: "a\nb"}} },
			"types[0].fields[0].help"},
		{"field placeholder with a control", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Placeholder: "a\x1bb"}}
		}, "types[0].fields[0].placeholder"},
		{"field default with markup", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Default: "<x>"}} },
			"types[0].fields[0].default"},
		{"field order beyond the last", func(o *PluginOpts) { o.Types[0].Fields = []Field{{Name: "f", Order: 1001}} },
			"types[0].fields[0].order"},
		{"field group which is not declared", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Group: "nowhere"}}
		}, "types[0].fields[0].group"},
		{"field group which is not a name", func(o *PluginOpts) {
			o.Types[0].Groups = []FieldGroup{{Name: "g", Title: "G"}}
			o.Types[0].Fields = []Field{{Name: "f", Group: "Not A Name"}}
		}, "types[0].fields[0].group"},
		{"group with no title", func(o *PluginOpts) { o.Types[0].Groups = []FieldGroup{{Name: "g"}} }, "types[0].groups[0].title"},
		{"group title with markup", func(o *PluginOpts) { o.Types[0].Groups = []FieldGroup{{Name: "g", Title: "<G>"}} },
			"types[0].groups[0].title"},
		{"group which is not a name", func(o *PluginOpts) { o.Types[0].Groups = []FieldGroup{{Name: "A_B", Title: "G"}} },
			"types[0].groups[0].name"},
		{"repeated group", func(o *PluginOpts) {
			o.Types[0].Groups = []FieldGroup{{Name: "g", Title: "G"}, {Name: "g", Title: "Again"}}
		}, "types[0].groups[1].name"},
		{"choice with no label", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Choices: []Choice{{Value: "v"}}}}
		}, "types[0].fields[0].choices[0].label"},
		{"choice with no value", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Choices: []Choice{{Label: "L"}}}}
		}, "types[0].fields[0].choices[0].value"},
		{"choice value with markup", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Choices: []Choice{{Value: "<v>", Label: "L"}}}}
		}, "types[0].fields[0].choices[0].value"},
		{"repeated choice", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Choices: []Choice{{Value: "v", Label: "A"}, {Value: "v", Label: "B"}}}}
		}, "types[0].fields[0].choices[1].value"},
		{"default which is not a choice", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Default: "x", Choices: []Choice{{Value: "v", Label: "V"}}}}
		}, "types[0].fields[0].default"},
		{"secret field with a default", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Secret: true, Default: "x"}}
		}, "types[0].fields[0].default"},
		{"secret field with choices", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Secret: true, Choices: []Choice{{Value: "v", Label: "V"}}}}
		}, "types[0].fields[0].default"},
		{"multiline field with a default", func(o *PluginOpts) {
			o.Types[0].Fields = []Field{{Name: "f", Multiline: true, Default: "x"}}
		}, "types[0].fields[0].default"},
		{"parameter in a group", func(o *PluginOpts) {
			o.Issuers[0].Parameters = []Field{{Name: "p", Group: "g"}}
		}, "issuers[0].parameters[0].group"},
		{"parameter default with markup", func(o *PluginOpts) {
			o.Issuers[0].Parameters = []Field{{Name: "p", Default: "<x>"}}
		}, "issuers[0].parameters[0].default"},
		{"parameter which is secret and has a default", func(o *PluginOpts) {
			o.Issuers[0].Parameters = []Field{{Name: "p", Secret: true, Default: "x"}}
		}, "issuers[0].parameters[0].default"},
		{"repeated parameter choice", func(o *PluginOpts) {
			o.Issuers[0].Parameters = []Field{{Name: "p", Choices: []Choice{{Value: "v", Label: "A"}, {Value: "v", Label: "B"}}}}
		}, "issuers[0].parameters[0].choices[1].value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOpts(clock)
			tc.apply(&opts)
			_, err := NewManager(fixtureOwner, opts)
			require.ErrorContains(t, err, tc.member)
			for _, text := range []string{"bold", "padded", "nowhere", "Not A Name", "KeyRound", "bogus", "example.test"} {
				require.NotContains(t, err.Error(), text, "a diagnostic never quotes a declaration")
			}
		})
	}
}

// What a hostile or mistaken plugin sends, which a host reads as an inventory: the same declarations are
// refused whatever built them, and a list too long to admit is refused before it costs an allocation.
func TestPresentationIsCheckedWhereAHostReadsIt(t *testing.T) {
	clock := timeutil.NewFakeClock()
	described, err := authorInventory(describedOpts(clock))
	require.NoError(t, err)
	_, err = managerFromInventory(fixtureOwner, proto.CloneOf(described))
	require.NoError(t, err, "the control: what was declared is read")
	for _, tc := range []struct {
		name   string
		mutate func(*pb.Inventory)
	}{
		{"unknown category", func(in *pb.Inventory) { in.GetTypes()[0].Category = "bogus" }},
		{"icon which is a URL", func(in *pb.Inventory) { in.GetTypes()[0].Icon = "https://example.test/key.svg" }},
		{"issuer icon which is a path", func(in *pb.Inventory) { in.GetIssuers()[0].Icon = "../key" }},
		{"title with markup", func(in *pb.Inventory) { in.GetTypes()[0].Title = "<b>x</b>" }},
		{"over-long description", func(in *pb.Inventory) { in.GetIssuers()[0].Description = strings.Repeat("x", 257) }},
		{"slot title with a line break", func(in *pb.Inventory) { in.GetSlots()[0].Title = "a\nb" }},
		{"input description with markup", func(in *pb.Inventory) { in.GetIssuers()[0].GetRequires()[0].Description = "<x>" }},
		{"field label with a control", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].Label = "a\x00b" }},
		{"field in no group", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].Group = "nowhere" }},
		{"order beyond the last", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].Order = cw.MaxFieldOrder + 1 }},
		{"default outside the choices", func(in *pb.Inventory) { in.GetTypes()[0].GetFields()[0].DefaultValue = "elsewhere" }},
		{"secret field with choices", func(in *pb.Inventory) {
			in.GetTypes()[0].GetFields()[1].Choices = []*pb.Choice{{Value: "v", Label: "V"}}
		}},
		{"too many groups", func(in *pb.Inventory) {
			in.GetTypes()[0].Groups = nil
			for i := range cw.MaxGroups + 1 {
				in.GetTypes()[0].Groups = append(in.GetTypes()[0].Groups,
					&pb.FieldGroup{Name: strings.Repeat("g", i+1), Title: "G"})
			}
		}},
		{"too many choices", func(in *pb.Inventory) {
			in.GetTypes()[0].GetFields()[0].DefaultValue, in.GetTypes()[0].GetFields()[0].Choices = "", nil
			for i := range cw.MaxChoices + 1 {
				in.GetTypes()[0].GetFields()[0].Choices = append(in.GetTypes()[0].GetFields()[0].Choices,
					&pb.Choice{Value: strings.Repeat("v", i+1), Label: "V"})
			}
		}},
		{"parameter in a group", func(in *pb.Inventory) { in.GetIssuers()[0].GetParameters()[0].Group = "connection" }},
		{"unparsed fields on a choice", func(in *pb.Inventory) {
			in.GetTypes()[0].GetFields()[0].GetChoices()[0].ProtoReflect().SetUnknown([]byte{0xfa, 0x3e, 0x01, 'x'})
		}},
		{"unparsed fields on a group", func(in *pb.Inventory) {
			in.GetTypes()[0].GetGroups()[0].ProtoReflect().SetUnknown([]byte{0xfa, 0x3e, 0x01, 'x'})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := proto.CloneOf(described)
			tc.mutate(in)
			m, err := managerFromInventory(fixtureOwner, in)
			require.Error(t, err)
			require.Nil(t, m)
		})
	}
}

// A form control is trusted entry: plugin text does not reach it, in either direction.
func TestFormPromptCarriesNoPresentation(t *testing.T) {
	plain := FormPrompt{Fields: []Field{{Name: "otp", Required: true, Secret: true, Format: "text"}}}
	require.NotNil(t, promptFrame("operation", plain))
	for name, field := range map[string]Field{
		"label": {Name: "otp", Label: "Code"}, "help": {Name: "otp", Help: "From your phone"},
		"placeholder": {Name: "otp", Placeholder: "123456"}, "group": {Name: "otp", Group: "g"},
		"default": {Name: "otp", Default: "0"}, "order": {Name: "otp", Order: 1},
		"choices": {Name: "otp", Choices: []Choice{{Value: "v", Label: "V"}}},
	} {
		require.Nil(t, promptFrame("operation", FormPrompt{Fields: []Field{field}}), name)
		require.Nil(t, promptFrame("operation", &FormPrompt{Fields: []Field{{Name: "ok"}, field}}), name)

		// And a host which receives one refuses it, whatever built it.
		raw := &pb.PromptRequest{Version: 1, OperationId: "operation", Kind: &pb.PromptRequest_FormMfa{
			FormMfa: &pb.Form{Fields: []*pb.Field{toField(field)}}}}
		_, err := readPrompt(raw)
		require.Equal(t, codes.InvalidArgument, status.Code(err), name)
	}
	got, err := readPrompt(promptFrame("operation", plain))
	require.NoError(t, err)
	require.Equal(t, plain, got)
}
