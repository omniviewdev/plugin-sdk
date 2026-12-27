package link_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

func ingressKeys() []link.KeyField {
	return []link.KeyField{
		{
			Kind:         link.KindAWSVPCID,
			Path:         `metadata.annotations.alb\.ingress\.kubernetes\.io/security-groups`,
			Split:        ",",
			Relationship: "uses",
		},
		{
			Kind:         link.KindAWSARN,
			Path:         `metadata.annotations.alb\.ingress\.kubernetes\.io/certificate-arn`,
			Split:        ",",
			Relationship: "uses",
		},
		{Kind: link.KindAWSELBDNS, Path: "status.loadBalancer.ingress.#.hostname", Relationship: "exposes"},
	}
}

func TestDeclarationsOfAnIngressAreValid(t *testing.T) {
	err := link.Validate(
		link.Declarations{Owner: "acme", Types: map[string][]link.KeyField{"ingresses": ingressKeys()}},
	)
	require.NoError(t, err)
}

func TestACoreKindIsDeclaredOnceAndNeverSensitive(t *testing.T) {
	kinds := link.Core().Kinds()
	require.Len(t, kinds, 22)
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = kind.Name
		assert.False(t, kind.Sensitive, kind.Name)
		assert.True(t, kind.Cardinality.Valid() && kind.Strength.Valid(), kind.Name)
		assert.False(t, strings.HasPrefix(kind.Name, "@"))
	}
	assert.IsIncreasing(t, names, "the table is in the order of the names, which Lookup depends on")
	exclusive := []string{
		link.KindAWSARN, link.KindAWSAccount, link.KindAWSEC2Instance, link.KindAWSELBDNS, link.KindK8sCluster,
		link.KindAWSVPCID, link.KindCephFSID, link.KindCephHost, link.KindCephPool, link.KindCephRBDImage,
	}
	for _, name := range exclusive {
		kind, _ := link.Core().Lookup(name)
		assert.Equal(t, link.Exclusive, kind.Cardinality, name)
		assert.Equal(t, link.Strong, kind.Strength, name)
	}
	for _, name := range []string{link.KindDNSName, link.KindIPAddress, link.KindAWSProfile} {
		kind, _ := link.Core().Lookup(name)
		assert.Equal(t, link.Shared, kind.Cardinality, name)
		assert.Equal(t, link.Weak, kind.Strength, name)
	}
	shared := []string{
		link.KindHTTPOrigin, link.KindX509SPKI, link.KindOCIRepository, link.KindOCIDigest, link.KindGitCommit,
		link.KindGitRepository,
	}
	for _, name := range shared {
		kind, _ := link.Core().Lookup(name)
		assert.Equal(t, link.Shared, kind.Cardinality, name)
		assert.Equal(t, link.Strong, kind.Strength, name)
	}
}

func TestADeclarationThatIsWrongIsRefusedWithWhatIsWrong(t *testing.T) {
	good := link.KeyField{Kind: link.KindAWSARN, Path: "status.arn"}
	tooMany := make([]link.KeyField, link.MaxKeyFieldsPerType+1)
	for i := range tooMany {
		tooMany[i] = link.KeyField{Kind: link.KindAWSARN, Path: "status.arn" + strings.Repeat("x", i)}
	}
	cases := map[string]struct {
		fields []link.KeyField
		want   string
	}{
		"a kind that begins with @": {[]link.KeyField{{Kind: "@uses/aws.arn", Path: "a"}}, "begins with @"},
		"a kind nobody declared": {
			[]link.KeyField{{Kind: "acme.serial", Path: "a"}},
			`"acme.serial" is neither`,
		},
		"no path":                    {[]link.KeyField{{Kind: link.KindAWSARN}}, "1 to 256 bytes"},
		"a path that does not parse": {[]link.KeyField{{Kind: link.KindAWSARN, Path: "a..b"}}, "empty member"},
		"a path of a query": {
			[]link.KeyField{{Kind: link.KindAWSARN, Path: `a.#(b=="c").d`}},
			"which a key may not",
		},
		"a separator of two characters": {
			[]link.KeyField{{Kind: link.KindAWSARN, Path: "a", Split: ", "}},
			"one ASCII character",
		},
		"a separator that is a letter": {
			[]link.KeyField{{Kind: link.KindAWSARN, Path: "a", Split: "a"}},
			"one ASCII character",
		},
		"a relationship with a slash": {
			[]link.KeyField{{Kind: link.KindAWSARN, Path: "a", Relationship: "uses/aws.arn"}},
			"relationship",
		},
		"a relationship that is too long": {
			[]link.KeyField{{Kind: link.KindAWSARN, Path: "a", Relationship: strings.Repeat("a", 65)}},
			"relationship",
		},
		"the same key twice":                {[]link.KeyField{good, good}, "repeats"},
		"more keys than a type may declare": {tooMany, "at most 16"},
		"the same key with the same condition twice": {
			[]link.KeyField{conditional(good, "spec.type", "LoadBalancer"), conditional(good, "spec.type", "LoadBalancer")},
			"repeats",
		},
		"a condition of no path": {
			[]link.KeyField{conditional(good, "", "x")}, "1 to 256 bytes",
		},
		"a condition of a path that does not parse": {
			[]link.KeyField{conditional(good, "a..b", "x")}, "empty member",
		},
		"a condition of a query": {
			[]link.KeyField{conditional(good, `a.#(b=="c").d`, "x")}, "which a key may not",
		},
		"a condition that reads every element": {
			[]link.KeyField{conditional(good, "spec.containers.#.name", "x")}, "uses #",
		},
		"a condition of no value": {
			[]link.KeyField{conditional(good, "spec.type")}, "lists 0 values",
		},
		"a condition of too many values": {
			[]link.KeyField{conditional(good, "spec.type", "a", "b", "c", "d", "e", "f", "g", "h", "i")}, "lists 9 values",
		},
		"a condition of a value of no text": {
			[]link.KeyField{conditional(good, "spec.type", "a", "")}, "value 1 of the condition",
		},
		"a condition of a value that is too long": {
			[]link.KeyField{conditional(good, "spec.type", strings.Repeat("a", link.MaxConditionValueBytes+1))},
			"text of 1 to 64 bytes",
		},
		"a condition of a value that is not UTF-8": {
			[]link.KeyField{conditional(good, "spec.type", "a\xffb")}, "text of 1 to 64 bytes",
		},
	}
	for name, c := range cases {
		err := link.Validate(link.Declarations{Owner: "acme", Types: map[string][]link.KeyField{"widgets": c.fields}})
		require.ErrorIs(t, err, link.ErrInvalid, name)
		require.ErrorContains(t, err, c.want, name)
		require.ErrorContains(t, err, `"widgets"`, name+" names the type")
	}
}

// conditional is the field with a condition that reads the text at path and lists the values.
func conditional(field link.KeyField, path string, values ...string) link.KeyField {
	field.When = &link.KeyCondition{Path: path, Values: values}
	return field
}

func TestAConditionIsNamedWithTheTypeAndTheKeyItIsOn(t *testing.T) {
	fields := []link.KeyField{
		{Kind: link.KindAWSARN, Path: "status.arn"},
		conditional(link.KeyField{Kind: link.KindAWSVPCID, Path: "spec.group"}, "spec.type"),
	}
	err := link.Validate(link.Declarations{Owner: "acme", Types: map[string][]link.KeyField{"widgets": fields}})
	require.ErrorIs(t, err, link.ErrInvalid)
	require.ErrorContains(t, err, `key 1 of the type "widgets"`)
	require.ErrorContains(t, err, "the condition")
}

func TestAConditionHoldsAsManyAndAsLongValuesAsTheBoundsAllow(t *testing.T) {
	values := make([]string, link.MaxConditionValues)
	for i := range values {
		values[i] = strings.Repeat(string(rune('a'+i)), link.MaxConditionValueBytes)
	}
	fields := []link.KeyField{
		{
			Kind: link.KindAWSARN, Path: "status.arn",
			When: &link.KeyCondition{Path: `metadata.annotations.example\.com/kind.0`, Values: values, Prefix: true},
		},
	}
	declared := link.Declarations{Owner: "acme", Types: map[string][]link.KeyField{"widgets": fields}}
	require.NoError(t, link.Validate(declared))
}

func TestAConditionPathNamesOnePlace(t *testing.T) {
	declare := func(path string) error {
		fields := []link.KeyField{conditional(link.KeyField{Kind: link.KindAWSARN, Path: "status.arn"}, path, "x")}
		return link.Validate(link.Declarations{Owner: "acme", Types: map[string][]link.KeyField{"widgets": fields}})
	}
	for _, path := range []string{
		"spec.type", "spec.containers.0.name", `metadata.annotations.example\.com/type`, `spec.a.\#.b`, `spec.a\#`, "7",
	} {
		require.NoError(t, declare(path), path)
	}
	for _, path := range []string{"#.type", "spec.#.type", "spec.items.#.a.#.b"} {
		require.ErrorContains(t, declare(path), "uses #", path)
	}
}

func TestTwoKeysThatDifferOnlyInTheirConditionAreTwoKeys(t *testing.T) {
	ebs := &link.KeyCondition{Path: "spec.csi.driver", Values: []string{"ebs.csi.aws.com"}}
	efs := &link.KeyCondition{Path: "spec.csi.driver", Values: []string{"efs.csi.aws.com"}}
	handle := link.KeyField{Kind: link.KindAWSEBSVolume, Path: "spec.csi.volumeHandle", Relationship: "backed_by"}
	declare := func(fields ...link.KeyField) error {
		return link.Validate(link.Declarations{Owner: "acme", Types: map[string][]link.KeyField{"volumes": fields}})
	}
	with := func(when *link.KeyCondition) link.KeyField {
		field := handle
		field.When = when
		return field
	}
	require.NoError(t, declare(with(ebs), with(efs)), "one path, two drivers")
	require.NoError(t, declare(with(nil), with(ebs)), "a field with a condition and one with none")
	require.NoError(t, declare(
		with(&link.KeyCondition{Path: "spec.csi.driver", Values: []string{"ebs.csi.aws.com"}, Prefix: true}),
		with(ebs),
	), "a prefix is another condition")
	require.NoError(t, declare(
		with(&link.KeyCondition{Path: "spec.csi.driver", Values: []string{"ebs.csi.aws.com", "x"}}),
		with(ebs),
	), "another list of values is another condition")
	require.NoError(t, declare(
		with(&link.KeyCondition{Path: "spec.driver", Values: []string{"ebs.csi.aws.com"}}),
		with(ebs),
	), "another path is another condition")

	twice := &link.KeyCondition{Path: "spec.csi.driver", Values: []string{"ebs.csi.aws.com"}}
	require.ErrorContains(t, declare(with(ebs), with(twice)), "repeats", "a condition that is equal is the same")
	require.ErrorContains(t, declare(with(nil), with(nil)), "repeats")
}

func TestASeparatorIsOneASCIICharacter(t *testing.T) {
	for _, sep := range []string{",", ";", "|", " ", "\t"} {
		err := link.Validate(
			link.Declarations{
				Owner: "acme",
				Types: map[string][]link.KeyField{"w": {{Kind: link.KindAWSARN, Path: "a", Split: sep}}},
			},
		)
		if sep == "\t" {
			require.Error(t, err, "a tab is no separator of a list that people write")
			continue
		}
		require.NoError(t, err, sep)
	}
}

func TestAPluginAddsKindsUnderItsOwnNameAndNeverSensitive(t *testing.T) {
	spec := link.KindSpec{Name: "acme.serial", Form: link.FormLower, Cardinality: link.Exclusive, Strength: link.Strong}
	kind, err := link.NewKind("acme", spec)
	require.NoError(t, err)
	assert.False(t, kind.Sensitive, "a plugin cannot make a kind sensitive")
	value, ok := kind.Normalize("  SN-0001 ")
	assert.True(t, ok)
	assert.Equal(t, "sn-0001", value)

	sensitive, err := link.NewSensitiveKind(
		"host",
		link.KindSpec{Name: "host.token", Form: link.FormExact, Cardinality: link.Exclusive, Strength: link.Strong},
	)
	require.NoError(t, err)
	assert.True(t, sensitive.Sensitive, "the host says that a kind is")

	bad := map[string]link.KindSpec{
		"another plugin's name": {
			Name:        "other.serial",
			Form:        link.FormExact,
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
		"a core kind": {
			Name:        "aws.arn",
			Form:        link.FormARN,
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
		"a name that begins with @": {
			Name:        "@acme.serial",
			Form:        link.FormExact,
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
		"no name part": {
			Name:        "acme.",
			Form:        link.FormExact,
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
		"capitals": {
			Name:        "acme.Serial",
			Form:        link.FormExact,
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
		"a double joint": {
			Name:        "acme.a--b",
			Form:        link.FormExact,
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
		"a name that is too long": {
			Name:        "acme." + strings.Repeat("a", 60),
			Form:        link.FormExact,
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
		"no form":        {Name: "acme.serial", Cardinality: link.Exclusive, Strength: link.Strong},
		"no cardinality": {Name: "acme.serial", Form: link.FormExact, Strength: link.Strong},
		"no strength":    {Name: "acme.serial", Form: link.FormExact, Cardinality: link.Shared},
		"a prefix on a form of none": {
			Name:        "acme.serial",
			Form:        link.FormExact,
			Prefix:      "x-",
			Cardinality: link.Shared,
			Strength:    link.Weak,
		},
		"a prefix that is not text": {
			Name:        "acme.serial",
			Form:        link.FormHex,
			Prefix:      "x y",
			Cardinality: link.Shared,
			Strength:    link.Weak,
		},
	}
	for name, spec := range bad {
		_, badErr := link.NewKind("acme", spec)
		require.ErrorIs(t, badErr, link.ErrInvalid, name)
	}
}

func TestEveryFormNormalizesItsOwnWay(t *testing.T) {
	forms := []struct {
		spec     link.KindSpec
		in, want string
	}{
		{link.KindSpec{Form: link.FormExact}, " Mixed-Case ", "Mixed-Case"},
		{link.KindSpec{Form: link.FormLower}, " Mixed-Case ", "mixed-case"},
		{link.KindSpec{Form: link.FormHex, Prefix: "dev-"}, "DEV-0A1B", "dev-0a1b"},
		{link.KindSpec{Form: link.FormARN}, "arn:aws:s3:::bucket", "arn:aws:s3:::bucket"},
		{link.KindSpec{Form: link.FormOrigin}, "HTTPS://Example.com:443", "https://example.com"},
		{link.KindSpec{Form: link.FormDNS}, "A.Example.com.", "a.example.com"},
	}
	for _, f := range forms {
		f.spec.Name, f.spec.Cardinality, f.spec.Strength = "acme.value", link.Shared, link.Weak
		kind, err := link.NewKind("acme", f.spec)
		require.NoError(t, err, string(f.spec.Form))
		got, ok := kind.Normalize(f.in)
		assert.True(t, ok, string(f.spec.Form))
		assert.Equal(t, f.want, got, string(f.spec.Form))
	}
	hex, _ := link.NewKind(
		"acme",
		link.KindSpec{
			Name:        "acme.id",
			Form:        link.FormHex,
			Prefix:      "dev-",
			Cardinality: link.Shared,
			Strength:    link.Weak,
		},
	)
	for _, in := range []string{"dev-", "dev-xyz", "other-0a1b", "dev-" + strings.Repeat("a", 65), ""} {
		_, ok := hex.Normalize(in)
		assert.False(t, ok, in)
	}
	exact, _ := link.NewKind(
		"acme",
		link.KindSpec{Name: "acme.id", Form: link.FormExact, Cardinality: link.Shared, Strength: link.Weak},
	)
	for _, in := range []string{"", "two words", "tab\tinside", "nul\x00"} {
		_, ok := exact.Normalize(in)
		assert.False(t, ok, in)
	}
}

func TestAKindThatAPluginAddsCanBeUsedByItsDeclarations(t *testing.T) {
	d := link.Declarations{
		Owner: "acme",
		Kinds: []link.KindSpec{
			{Name: "acme.serial", Form: link.FormLower, Cardinality: link.Exclusive, Strength: link.Strong},
		},
		Types: map[string][]link.KeyField{"widgets": {{Kind: "acme.serial", Path: "status.serial"}}},
	}
	require.NoError(t, link.Validate(d))

	d.Kinds = append(d.Kinds, d.Kinds[0])
	require.ErrorIs(t, link.Validate(d), link.ErrInvalid, "a kind is declared once")

	d.Kinds = make([]link.KindSpec, link.MaxKindSpecs+1)
	require.ErrorIs(t, link.Validate(d), link.ErrInvalid, "a plugin adds at most 32 kinds")
}

func TestAConnectionDeclaresWhatItReaches(t *testing.T) {
	keys := []link.ConnectionKey{
		{Kind: link.KindK8sCluster, Value: "0123ABCD-0123-4ABC-8DEF-0123456789AB"},
		{Kind: link.KindAWSAccount, Value: "123456789012"},
	}
	require.NoError(t, link.Validate(link.Declarations{Owner: "acme", Connection: keys}))

	cases := map[string][]link.ConnectionKey{
		"a kind nobody declared":   {{Kind: "acme.serial", Value: "1"}},
		"a value its kind refuses": {{Kind: link.KindAWSAccount, Value: "12345"}},
		"the same key in two spellings": {
			{Kind: link.KindK8sCluster, Value: "0123abcd01234abc8def0123456789ab"},
			{Kind: link.KindK8sCluster, Value: "0123ABCD-0123-4ABC-8DEF-0123456789AB"},
		},
		"too many": func() []link.ConnectionKey {
			out := make([]link.ConnectionKey, link.MaxConnectionKeys+1)
			for i := range out {
				out[i] = link.ConnectionKey{
					Kind:  link.KindAWSAccount,
					Value: strings.Repeat("1", 11) + string(rune('0'+i%10)),
				}
			}
			return out
		}(),
	}
	for name, keys := range cases {
		require.ErrorIs(t, link.Validate(link.Declarations{Owner: "acme", Connection: keys}), link.ErrInvalid, name)
	}
}

func TestATableRefusesAKindDeclaredTwiceAndAKindThatIsNotMade(t *testing.T) {
	kind, err := link.NewKind(
		"acme",
		link.KindSpec{Name: "acme.serial", Form: link.FormExact, Cardinality: link.Shared, Strength: link.Weak},
	)
	require.NoError(t, err)
	table, err := link.Core().With(kind)
	require.NoError(t, err)
	_, found := table.Lookup("acme.serial")
	assert.True(t, found)
	_, found = link.Core().Lookup("acme.serial")
	assert.False(t, found, "a table that is made from the core table leaves it alone")

	_, err = table.With(kind)
	require.ErrorIs(t, err, link.ErrInvalid)
	core, _ := link.Core().Lookup(link.KindAWSARN)
	_, err = link.Core().With(core)
	require.ErrorIs(t, err, link.ErrInvalid, "nothing redeclares a core kind")
	_, err = link.Core().With(link.Kind{Name: "acme.zero"})
	require.ErrorIs(t, err, link.ErrInvalid, "a kind that NewKind did not make has no normalizer")
}

func TestThePairRuleOfTheSDKJoinsTwoSharedStrongKinds(t *testing.T) {
	rules := link.PairRules()
	require.Len(t, rules, 1)
	assert.Equal(
		t,
		link.PairRule{
			Kind:         link.KindX509SPKI,
			With:         link.KindHTTPOrigin,
			Relationship: "same_resource",
			Strength:     link.Strong,
		},
		rules[0],
	)
	for _, name := range []string{rules[0].Kind, rules[0].With} {
		kind, _ := link.Core().Lookup(name)
		assert.Equal(t, link.Shared, kind.Cardinality, name)
		assert.Equal(t, link.Strong, kind.Strength, name)
	}
}
