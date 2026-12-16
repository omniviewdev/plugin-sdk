package action_test

import (
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

// follower is a finite read action on one instance that follows the record of that instance.
func follower() action.Descriptor {
	return action.Descriptor{
		ID: "summary", Scope: action.ScopeInstance, Effect: action.EffectRead,
		Follows: &action.Follows{Self: true},
	}
}

func followTypes(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "acme/T" + strconv.Itoa(i)
	}
	return out
}

func TestDescriptorFollowsGolden(t *testing.T) {
	expected := []action.Descriptor{
		{
			ID: "inspect-payload", Label: "Inspect payload", Description: "Describe the payload of one object.",
			Icon: "inspect", Scope: action.ScopeInstance, Effect: action.EffectRead, Hidden: true,
			Follows: &action.Follows{Self: true},
		},
		{
			ID: "access-review", Label: "Access review", Description: "Say who may do what.", Icon: "shield",
			Scope: action.ScopeInstance, Effect: action.EffectRead,
			ParamsSchema: &action.Schema{
				Properties:           map[string]action.SchemaProperty{"search": {Type: action.SchemaString}},
				AdditionalProperties: new(false),
			},
			Follows: &action.Follows{
				Types: []string{"acme/Role", "acme/RoleBinding", "acme/ClusterRole", "acme/ClusterRoleBinding"},
				Where: action.FollowEverywhere,
			},
			MinIntervalMs: 1000,
		},
		{
			ID: "group-summary", Label: "Group summary", Scope: action.ScopeInstance, Effect: action.EffectRead,
			Follows: &action.Follows{
				Self: true, Types: []string{"acme/Widget", "acme/Gadget"}, Where: action.FollowNamed, Dimension: "group",
			},
			MinIntervalMs: 2000,
		},
		{
			ID: "list-rollup", Label: "List rollup", Scope: action.ScopeType, Effect: action.EffectRead,
			Follows:       &action.Follows{Types: []string{"acme/Widget"}, Where: action.FollowTarget},
			MinIntervalMs: 250,
		},
		{
			ID: "estate-health", Label: "Estate health", Scope: action.ScopeConnection, Effect: action.EffectRead,
			Follows:       &action.Follows{Types: []string{"acme/Node"}, Where: action.FollowEverywhere},
			MinIntervalMs: 600000,
		},
	}
	golden, err := os.ReadFile("testdata/descriptors_follows.json")
	require.NoError(t, err)
	var decoded []action.Descriptor
	require.NoError(t, json.Unmarshal(golden, &decoded))
	require.Equal(t, expected, decoded)
	require.NoError(t, action.ValidateCatalog(decoded))

	encoded, err := json.Marshal(expected)
	require.NoError(t, err)
	require.Equal(t, exactJSONValue(t, golden), exactJSONValue(t, encoded))

	for i, want := range []struct {
		digest string
		size   int
	}{
		{"71499a1a2430444e975b9a391ad6282c7d60553e624268c88e799ba9c4b92099", 210},
		{"54f054ba588cb5d2bd94d593504cc78766ebc7a466cdd7c79a9018bb169946ce", 396},
		{"edf8a5f68f3c982981b9f58e9040df7fa317b32bf5e0fa9743c4371868ba0303", 245},
		{"893cb1cf9951d95766f73744450c63e7363b94e47634475300be876f12d1843d", 191},
		{"272a3902c7cbd606c6940fe734862a4304206dfd01a5b01c56f71dc954c4cdc9", 206},
	} {
		digest, digestErr := action.DescriptorDigest(decoded[i])
		require.NoError(t, digestErr)
		require.Equal(t, want.digest, digest, decoded[i].ID)
		raw, marshalErr := json.Marshal(decoded[i])
		require.NoError(t, marshalErr)
		require.Len(t, raw, want.size, decoded[i].ID)
		size, sizeErr := action.DescriptorJSONSize(decoded[i])
		require.NoError(t, sizeErr)
		require.Equal(t, want.size, size, "the footprint counts the follows members: %s", decoded[i].ID)
	}
}

// A descriptor that declares no Follows and no interval emits neither member, so the bytes and the digest it had before
// the members existed hold: TestDescriptorWithoutPreviewKeepsItsDigest pins the digests of the first golden file.
func TestDescriptorWithoutFollowsEmitsNoMember(t *testing.T) {
	for _, file := range []string{"testdata/descriptors.json", "testdata/descriptors_preview.json"} {
		golden, err := os.ReadFile(file)
		require.NoError(t, err)
		var decoded []action.Descriptor
		require.NoError(t, json.Unmarshal(golden, &decoded))
		require.NotEmpty(t, decoded)
		for _, d := range decoded {
			encoded, marshalErr := json.Marshal(d)
			require.NoError(t, marshalErr)
			require.NotContains(t, string(encoded), `"follows"`, d.ID)
			require.NotContains(t, string(encoded), `"minIntervalMs"`, d.ID)
		}
	}
}

func TestValidateDescriptorFollows(t *testing.T) {
	typed := func(f action.Follows) func(*action.Descriptor) {
		return func(d *action.Descriptor) { d.Follows = &f }
	}
	scoped := func(scope action.Scope, f action.Follows) func(*action.Descriptor) {
		return func(d *action.Descriptor) { d.Scope, d.Follows = scope, &f }
	}
	interval := func(ms uint32) func(*action.Descriptor) {
		return func(d *action.Descriptor) { d.MinIntervalMs = ms }
	}
	everywhere := action.Follows{Types: followTypes(1), Where: action.FollowEverywhere}
	named := action.Follows{Types: followTypes(1), Where: action.FollowNamed, Dimension: "group"}
	target := action.Follows{Types: followTypes(1), Where: action.FollowTarget}

	for _, tc := range []struct {
		name    string
		mutate  func(*action.Descriptor)
		refusal string // A fragment of the error, or empty for a descriptor that is admitted.
	}{
		{"self", func(*action.Descriptor) {}, ""},
		{"types everywhere", typed(everywhere), ""},
		{"types target on an instance action", typed(target), ""},
		{"types named on an instance action", typed(named), ""},
		{"self and types", typed(action.Follows{Self: true, Types: followTypes(2), Where: action.FollowEverywhere}), ""},
		{"sixteen types", typed(action.Follows{Types: followTypes(16), Where: action.FollowEverywhere}), ""},
		{"longest type", typed(action.Follows{
			Types: []string{strings.Repeat("é", 128)}, Where: action.FollowEverywhere,
		}), ""},
		{"longest dimension", typed(action.Follows{
			Types: followTypes(1), Where: action.FollowNamed, Dimension: strings.Repeat("d", 128),
		}), ""},
		{"types everywhere on a type action", scoped(action.ScopeType, everywhere), ""},
		{"types target on a type action", scoped(action.ScopeType, target), ""},
		{"types everywhere on a connection action", scoped(action.ScopeConnection, everywhere), ""},
		{"hidden", func(d *action.Descriptor) { d.Hidden = true }, ""},
		{"default interval", interval(0), ""},
		{"shortest interval", interval(250), ""},
		{"longest interval", interval(600000), ""},

		{"write", func(d *action.Descriptor) { d.Effect = action.EffectWrite }, "follows requires a read action"},
		{"destructive", func(d *action.Descriptor) {
			d.Effect, d.Confirmation = action.EffectDestructive, confirmationFixture()
		}, "follows requires a read action"},
		{"open-ui", func(d *action.Descriptor) { d.Effect = action.EffectOpenUI }, "follows requires a read action"},
		{"stream", func(d *action.Descriptor) { d.Streaming = true }, "follows requires a finite action"},
		{"stream with cancellation", func(d *action.Descriptor) {
			d.Streaming, d.Cancellation = true, action.CancellationStop
		}, "follows requires a finite action"},
		{"confirmation", func(d *action.Descriptor) { d.Confirmation = confirmationFixture() }, "without confirmation"},
		{"self on a type action", scoped(action.ScopeType, action.Follows{Self: true}), "self requires instance scope"},
		{
			"self on a connection action", scoped(action.ScopeConnection, action.Follows{Self: true}),
			"self requires instance scope",
		},
		{"self on a plugin action", scoped(action.ScopePlugin, action.Follows{Self: true}), "self requires instance scope"},
		{"nothing to follow", typed(action.Follows{}), "declares nothing to follow"},
		{"where alone", typed(action.Follows{Where: action.FollowEverywhere}), "declares nothing to follow"},
		{"empty types", typed(action.Follows{Self: true, Types: []string{}}), "types must not be empty"},
		{"seventeen types", typed(action.Follows{Types: followTypes(17), Where: action.FollowEverywhere}), "too many types"},
		{"types on a plugin action", scoped(action.ScopePlugin, everywhere), "requires an action with a connection"},
		{"empty type", typed(action.Follows{Types: []string{""}, Where: action.FollowEverywhere}), "invalid follows type"},
		{"type that is not UTF-8", typed(action.Follows{
			Types: []string{"\xff"}, Where: action.FollowEverywhere,
		}), "invalid follows type"},
		{"257-byte type", typed(action.Follows{
			Types: []string{strings.Repeat("t", 257)}, Where: action.FollowEverywhere,
		}), "invalid follows type"},
		{"repeated type", typed(action.Follows{
			Types: []string{"acme/A", "acme/B", "acme/A"}, Where: action.FollowEverywhere,
		}), "a type twice"},
		{"types without where", typed(action.Follows{Types: followTypes(1)}), "types require where"},
		{"unknown where", typed(action.Follows{Types: followTypes(1), Where: "nearby"}), "unknown follows where"},
		{"case of where", typed(action.Follows{Types: followTypes(1), Where: "Everywhere"}), "unknown follows where"},
		{"where without types", typed(action.Follows{Self: true, Where: action.FollowEverywhere}), "where requires types"},
		{"dimension without types", typed(action.Follows{Self: true, Dimension: "group"}), "dimension requires where named"},
		{"dimension with everywhere", typed(action.Follows{
			Types: followTypes(1), Where: action.FollowEverywhere, Dimension: "group",
		}), "dimension requires where named"},
		{"dimension with target", typed(action.Follows{
			Types: followTypes(1), Where: action.FollowTarget, Dimension: "group",
		}), "dimension requires where named"},
		{"named without a dimension", typed(action.Follows{
			Types: followTypes(1), Where: action.FollowNamed,
		}), "named requires a dimension"},
		{"dimension that is not UTF-8", typed(action.Follows{
			Types: followTypes(1), Where: action.FollowNamed, Dimension: "\xff",
		}), "invalid follows dimension"},
		{"129-byte dimension", typed(action.Follows{
			Types: followTypes(1), Where: action.FollowNamed, Dimension: strings.Repeat("d", 129),
		}), "invalid follows dimension"},
		{"named on a type action", scoped(action.ScopeType, named), "named requires instance scope"},
		{"named on a connection action", scoped(action.ScopeConnection, named), "named requires instance scope"},
		{"target on a connection action", scoped(action.ScopeConnection, target), "target requires instance or type scope"},
		{"interval of 1 ms", interval(1), "minimum interval out of range"},
		{"interval of 249 ms", interval(249), "minimum interval out of range"},
		{"interval of 600001 ms", interval(600001), "minimum interval out of range"},
		{"largest interval", interval(math.MaxUint32), "minimum interval out of range"},
		{"interval without follows", func(d *action.Descriptor) {
			d.Follows, d.MinIntervalMs = nil, 1000
		}, "minimum interval requires follows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := follower()
			tc.mutate(&d)
			err := action.Validate(d)
			_, digestErr := action.DescriptorDigest(d)
			_, sizeErr := action.DescriptorJSONSize(d)
			if tc.refusal != "" {
				require.ErrorContains(t, err, tc.refusal)
				require.Error(t, digestErr)
				require.Error(t, sizeErr)
				return
			}
			require.NoError(t, err)
			require.NoError(t, digestErr)
			require.NoError(t, sizeErr)
			raw, marshalErr := json.Marshal(d)
			require.NoError(t, marshalErr)
			var back action.Descriptor
			require.NoError(t, json.Unmarshal(raw, &back))
			require.Equal(t, d, back)
		})
	}
}

func TestDescriptorFollowsDecodeRefusals(t *testing.T) {
	member := func(body string) string {
		return `{"id":"a","scope":"instance","streaming":false,"effect":"read",` + body + `}`
	}
	for _, tc := range []struct{ name, raw string }{
		{"null follows", member(`"follows":null`)},
		{"follows is a string", member(`"follows":"self"`)},
		{"follows is a list", member(`"follows":["self"]`)},
		{"follows is a flag", member(`"follows":true`)},
		{"empty follows", member(`"follows":{}`)},
		{"unknown follows member", member(`"follows":{"self":true,"private-marker":1}`)},
		{"case of a follows member", member(`"follows":{"Self":true}`)},
		{"case of follows", member(`"Follows":{"self":true}`)},
		{"duplicate follows member", member(`"follows":{"self":true,"self":true}`)},
		{"duplicate follows", member(`"follows":{"self":true},"follows":{"self":true}`)},
		{"null self", member(`"follows":{"self":null}`)},
		{"null types", member(`"follows":{"self":true,"types":null}`)},
		{"null where", member(`"follows":{"types":["a"],"where":null}`)},
		{"null dimension", member(`"follows":{"types":["a"],"where":"named","dimension":null}`)},
		{"self is a string", member(`"follows":{"self":"yes"}`)},
		{"types is a string", member(`"follows":{"types":"a","where":"everywhere"}`)},
		{"type is a number", member(`"follows":{"types":[1],"where":"everywhere"}`)},
		{"null type", member(`"follows":{"types":["a",null],"where":"everywhere"}`)},
		{"empty types", member(`"follows":{"self":true,"types":[]}`)},
		{"where is a number", member(`"follows":{"types":["a"],"where":1}`)},
		{"unknown where", member(`"follows":{"types":["a"],"where":"private-marker"}`)},
		{"types without where", member(`"follows":{"types":["a"]}`)},
		{"named without a dimension", member(`"follows":{"types":["a"],"where":"named"}`)},
		{"dimension without named", member(`"follows":{"types":["a"],"where":"target","dimension":"d"}`)},
		{"repeated type", member(`"follows":{"types":["a","a"],"where":"everywhere"}`)},
		{"follows on a write", `{"id":"a","scope":"instance","streaming":false,"effect":"write","follows":{"self":true}}`},
		{"follows on a stream", `{"id":"a","scope":"instance","streaming":true,"effect":"read","follows":{"self":true}}`},
		{"follows with a confirmation", member(`"follows":{"self":true},"confirmation":{"title":"T","label":"L"}`)},
		{"self on a type action", `{"id":"a","scope":"type","streaming":false,"effect":"read","follows":{"self":true}}`},
		{"null interval", member(`"follows":{"self":true},"minIntervalMs":null`)},
		{"interval is a string", member(`"follows":{"self":true},"minIntervalMs":"250"`)},
		{"negative interval", member(`"follows":{"self":true},"minIntervalMs":-1`)},
		{"fractional interval", member(`"follows":{"self":true},"minIntervalMs":250.5`)},
		{"exponent interval", member(`"follows":{"self":true},"minIntervalMs":1e3`)},
		{"interval over 32 bits", member(`"follows":{"self":true},"minIntervalMs":4294967296`)},
		{"interval of 249 ms", member(`"follows":{"self":true},"minIntervalMs":249`)},
		{"interval of 600001 ms", member(`"follows":{"self":true},"minIntervalMs":600001`)},
		{"interval without follows", member(`"minIntervalMs":1000`)},
		{"case of the interval member", member(`"follows":{"self":true},"MinIntervalMs":1000`)},
		{"duplicate interval", member(`"follows":{"self":true},"minIntervalMs":1000,"minIntervalMs":2000`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := validDescriptor()
			d := original
			err := json.Unmarshal([]byte(tc.raw), &d)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-marker")
			require.Equal(t, original, d)
		})
	}

	var ok action.Descriptor
	both := member(`"follows":{"self":true,"types":["a"],"where":"everywhere"},"minIntervalMs":250`)
	require.NoError(t, json.Unmarshal([]byte(both), &ok))
	require.Equal(t, &action.Follows{Self: true, Types: []string{"a"}, Where: action.FollowEverywhere}, ok.Follows)
	require.EqualValues(t, 250, ok.MinIntervalMs)
	// The zero interval is the absence of one, as an empty preview is of a preview.
	var none action.Descriptor
	require.NoError(t, json.Unmarshal([]byte(member(`"follows":{"self":true},"minIntervalMs":0`)), &none))
	require.Zero(t, none.MinIntervalMs)
}

// The footprint that bounds a descriptor must equal the bytes it encodes to, for every shape of the new members.
func TestDescriptorFollowsJSONSize(t *testing.T) {
	escaped := follower()
	escaped.Follows = &action.Follows{
		Self:      true,
		Types:     []string{"acme/<Widget>&", "é\u2028", `quote"back\slash`, "tab\t", "\u007f"},
		Where:     action.FollowNamed,
		Dimension: "grp<\u2029>",
	}
	escaped.MinIntervalMs = 599999

	both := follower()
	both.Follows = &action.Follows{Self: true, Types: followTypes(16), Where: action.FollowEverywhere}
	both.MinIntervalMs = 250

	byType := follower()
	byType.Scope = action.ScopeType
	byType.Follows = &action.Follows{Types: followTypes(1), Where: action.FollowTarget}

	for _, d := range []action.Descriptor{follower(), escaped, both, byType} {
		raw, err := json.Marshal(d)
		require.NoError(t, err)
		size, err := action.DescriptorJSONSize(d)
		require.NoError(t, err)
		require.Equal(t, len(raw), size)
		var decoded action.Descriptor
		require.NoError(t, json.Unmarshal(raw, &decoded))
		require.Equal(t, d, decoded)
	}
}

func TestDescriptorFollowsIsPartOfThePin(t *testing.T) {
	plain := follower()
	plain.Follows = nil
	seen := map[string]string{}
	pin := func(name string, d action.Descriptor) {
		t.Helper()
		digest, err := action.DescriptorDigest(d)
		require.NoError(t, err, name)
		if prior, exists := seen[digest]; exists {
			t.Fatalf("the digest does not tell %s from %s", name, prior)
		}
		seen[digest] = name
	}
	with := func(f action.Follows, ms uint32) action.Descriptor {
		d := plain
		d.Follows, d.MinIntervalMs = &f, ms
		return d
	}
	pin("no follows", plain)
	pin("self", with(action.Follows{Self: true}, 0))
	pin("self with an interval", with(action.Follows{Self: true}, 250))
	pin("self with another interval", with(action.Follows{Self: true}, 251))
	pin("a type", with(action.Follows{Types: []string{"acme/A"}, Where: action.FollowEverywhere}, 0))
	pin("another type", with(action.Follows{Types: []string{"acme/B"}, Where: action.FollowEverywhere}, 0))
	pin("two types", with(action.Follows{Types: []string{"acme/A", "acme/B"}, Where: action.FollowEverywhere}, 0))
	pin("the same types in another order", with(action.Follows{
		Types: []string{"acme/B", "acme/A"}, Where: action.FollowEverywhere,
	}, 0))
	pin("target", with(action.Follows{Types: []string{"acme/A"}, Where: action.FollowTarget}, 0))
	pin("named", with(action.Follows{Types: []string{"acme/A"}, Where: action.FollowNamed, Dimension: "a"}, 0))
	pin("named by another dimension", with(action.Follows{
		Types: []string{"acme/A"}, Where: action.FollowNamed, Dimension: "b",
	}, 0))
	pin("self and a type", with(action.Follows{Self: true, Types: []string{"acme/A"}, Where: action.FollowEverywhere}, 0))
}

func TestDescriptorCloneOwnsFollows(t *testing.T) {
	d := follower()
	d.Follows = &action.Follows{
		Self: true, Types: []string{"acme/A", "acme/B"}, Where: action.FollowNamed, Dimension: "group",
	}
	d.MinIntervalMs = 2000
	before, err := json.Marshal(d)
	require.NoError(t, err)
	clone := d.Clone()
	require.Equal(t, d, clone)

	clone.Follows.Types[0] = "acme/Other"
	clone.Follows.Self = false
	clone.Follows.Where = action.FollowEverywhere
	clone.Follows.Dimension = ""
	clone.MinIntervalMs = 250

	after, err := json.Marshal(d)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after), "mutating a clone changed the pinned original")

	bare := validDescriptor()
	require.Nil(t, bare.Clone().Follows)
}

func TestDescriptorMinInterval(t *testing.T) {
	d := follower()
	require.Equal(t, time.Second, d.MinInterval(), "zero declares the default interval")
	d.MinIntervalMs = 250
	require.Equal(t, 250*time.Millisecond, d.MinInterval())
	d.MinIntervalMs = 600000
	require.Equal(t, 10*time.Minute, d.MinInterval())
}
