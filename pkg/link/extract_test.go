package link_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

const ingress = `{
  "metadata": {"name": "web", "annotations": {
    "alb.ingress.kubernetes.io/security-groups": "sg-0123456789abcdef0, SG-0fedcba9876543210 ,web-group,",
    "alb.ingress.kubernetes.io/certificate-arn":
      "arn:aws:acm:us-east-1:123456789012:certificate/abc,arn:aws:acm:us-east-1:123456789012:certificate/def"
  }},
  "status": {"loadBalancer": {"ingress": [
    {"hostname": "k8s-web-1234567890.us-east-1.elb.amazonaws.com"},
    {"hostname": "classic.example.org"},
    {"ip": "192.0.2.10"}
  ]}}
}`

func extractor(t *testing.T, fields []link.KeyField) *link.Extractor {
	t.Helper()
	e, err := link.NewExtractor(link.Core(), fields)
	require.NoError(t, err)
	return e
}

func TestAnIngressGivesItsReferencesInTheOrderOfItsFields(t *testing.T) {
	var drops []link.Drop
	keys := extractor(t, ingressKeys()).Extract([]byte(ingress), nil, func(d link.Drop) { drops = append(drops, d) })

	assert.Equal(t, []link.Key{
		{Kind: link.KindAWSVPCID, Value: "sg-0123456789abcdef0", Relationship: "uses"},
		{Kind: link.KindAWSVPCID, Value: "sg-0fedcba9876543210", Relationship: "uses"},
		{Kind: link.KindAWSARN, Value: "arn:aws:acm:us-east-1:123456789012:certificate/abc", Relationship: "uses"},
		{Kind: link.KindAWSARN, Value: "arn:aws:acm:us-east-1:123456789012:certificate/def", Relationship: "uses"},
		{Kind: link.KindAWSELBDNS, Value: "k8s-web-1234567890.us-east-1.elb.amazonaws.com", Relationship: "exposes"},
	}, keys)
	assert.Equal(t, []link.Drop{
		{Kind: link.KindAWSVPCID, Reason: link.DropUnresolved},
		{Kind: link.KindAWSELBDNS, Reason: link.DropUnresolved},
	}, drops, "a group name and a hostname that is no load balancer's are counted by kind, and sent nowhere")
}

func TestARecordWithNothingDeclaredGivesNothingAndCountsNothing(t *testing.T) {
	var drops int
	keys := extractor(
		t,
		ingressKeys(),
	).Extract([]byte(`{"metadata":{"name":"bare"}}`), nil, func(link.Drop) { drops++ })
	assert.Empty(t, keys)
	assert.Zero(t, drops)
	assert.Empty(t, extractor(t, nil).Extract([]byte(ingress), nil, nil))
}

func TestAListOfTextsAndAFieldThatIsNoTextAreRead(t *testing.T) {
	fields := []link.KeyField{
		{Kind: link.KindAWSVPCID, Path: "securityGroups", Relationship: "uses"},
		{Kind: link.KindAWSARN, Path: "arn"},
		{Kind: link.KindAWSAccount, Path: "account"},
		{Kind: link.KindAWSARN, Path: "listeners.#.certificates.#.arn", Relationship: "uses"},
	}
	body := `{"securityGroups": ["sg-0123456789abcdef0", "sg-0123456789abcdef0", 7, null, {"a": 1}],
	  "arn": "arn:aws:ec2:us-east-1:123456789012:instance/i-0123456789abcdef0", "account": 123456789012,
	  "listeners": [
	    {"certificates": [{"arn": "arn:aws:acm:us-east-1:123456789012:certificate/a"}]},
	    {"certificates": []},
	    {"certificates": [{"arn": "arn:aws:acm:us-east-1:123456789012:certificate/b"}]}]}`
	counts := map[link.Drop]int{}
	keys := extractor(t, fields).Extract([]byte(body), nil, func(d link.Drop) { counts[d]++ })

	assert.Equal(t, []link.Key{
		{Kind: link.KindAWSVPCID, Value: "sg-0123456789abcdef0", Relationship: "uses"},
		{Kind: link.KindAWSARN, Value: "arn:aws:ec2:us-east-1:123456789012:instance/i-0123456789abcdef0"},
		{Kind: link.KindAWSARN, Value: "arn:aws:acm:us-east-1:123456789012:certificate/a", Relationship: "uses"},
		{Kind: link.KindAWSARN, Value: "arn:aws:acm:us-east-1:123456789012:certificate/b", Relationship: "uses"},
	}, keys, "a value that a record carries twice is one key")
	assert.Equal(t, map[link.Drop]int{
		{Kind: link.KindAWSVPCID, Reason: link.DropNotText}:   2,
		{Kind: link.KindAWSAccount, Reason: link.DropNotText}: 1,
	}, counts, "a number and an object name nothing; a null is no value")
}

func TestAValueOverTheBoundIsDroppedAndCounted(t *testing.T) {
	fields := []link.KeyField{{Kind: link.KindAWSARN, Path: "arn"}, {Kind: link.KindAWSARN, Path: "more", Split: ","}}
	body := `{"arn": "arn:aws:s3:::` + strings.Repeat(
		"a",
		link.MaxKeyValueBytes,
	) + `", "more": "arn:aws:s3:::ok,arn:aws:s3:::` + strings.Repeat(
		"b",
		link.MaxKeyValueBytes,
	) + `"}`
	var drops []link.Drop
	keys := extractor(t, fields).Extract([]byte(body), nil, func(d link.Drop) { drops = append(drops, d) })

	assert.Equal(t, []link.Key{{Kind: link.KindAWSARN, Value: "arn:aws:s3:::ok"}}, keys)
	assert.Equal(
		t,
		[]link.Drop{
			{Kind: link.KindAWSARN, Reason: link.DropTooLong},
			{Kind: link.KindAWSARN, Reason: link.DropTooLong},
		},
		drops,
	)
}

func TestARecordCarriesAtMostThirtyTwoKeysAndTheFieldsDeclaredFirstStay(t *testing.T) {
	var list []string
	for i := range link.MaxKeysPerResource + 5 {
		list = append(list, "i-"+strings.Repeat("0", 6)+string(rune('a'+i%6))+string(rune('0'+i/6)))
	}
	fields := []link.KeyField{
		{Kind: link.KindAWSEC2Instance, Path: "ids", Split: ","},
		{Kind: link.KindAWSAccount, Path: "account"},
	}
	body := `{"ids": "` + strings.Join(list, ",") + `", "account": "123456789012"}`
	counts := make(map[link.DropReason]int)
	keys := extractor(t, fields).Extract([]byte(body), nil, func(d link.Drop) { counts[d.Reason]++ })

	assert.Len(t, keys, link.MaxKeysPerResource)
	assert.Equal(
		t,
		link.KindAWSEC2Instance,
		keys[len(keys)-1].Kind,
		"the instances declared first stay, the account is the one cut",
	)
	assert.Equal(t, 6, counts[link.DropOverCap], "five instances and the account are cut")

	// The cap counts from where the keys of this record begin, so a caller can reuse one buffer for every record.
	again := extractor(t, fields).Extract([]byte(`{"account": "123456789012"}`), keys[:1], nil)
	assert.Len(t, again, 2)
}

func TestTheExtractorIsMadeOnlyFromDeclarationsThatAreValid(t *testing.T) {
	_, err := link.NewExtractor(link.Core(), []link.KeyField{{Kind: link.KindAWSARN, Path: "a.#"}})
	require.ErrorIs(t, err, link.ErrInvalid)
	_, err = link.NewExtractor(link.Core(), []link.KeyField{{Kind: "acme.serial", Path: "a"}})
	require.ErrorIs(t, err, link.ErrInvalid)
}

func TestAPathIsReadAsGJSONReadsIt(t *testing.T) {
	body := `{"a": {"b.c": "dotted", "d": ["x", "y"], "e": [{"f": "p"}, {"f": "q"}]}, "7": "seven", "g/h": "slash"}`
	accepted := map[string]string{
		"a.d.1":               "y",
		`a.b\.c`:              "dotted",
		"a.e.#.f":             `["p","q"]`,
		"7":                   "seven",
		"g/h":                 "slash",
		"a.e.0.f":             "p",
		"status.deep.deeper":  "",
		"metadata.name-space": "",
	}
	for path, want := range accepted {
		require.NoError(t, link.ValidPath(path), path)
		assert.Equal(t, want, gjson.Get(body, path).String(), path)
	}
	refused := []string{
		"", ".", "a.", ".a", "a..b", "a.#", "#", `a\`, "a.*", "a?b", "a|b", "@this", "a.@reverse", `a.#(b=="c")`, "a.#(b)#.c",
		"{a,b}", "[a,b]", "!true", "a.(b)", `a."b"`, "a\x00b", "a\nb", strings.Repeat("a", link.MaxPathBytes+1), "a.\xff",
	}
	for _, path := range refused {
		require.ErrorIs(t, link.ValidPath(path), link.ErrInvalid, "%q", path)
	}
	for _, path := range []string{`a\*`, `a\?b`, `a\|b`, `a\@b`, `a\#`, `a.\#.b`, `a\(b\)`} {
		require.NoError(t, link.ValidPath(path), "an escaped character is part of a name: %q", path)
	}
}

func TestATypedIdentifierIsEveryKindItCouldBe(t *testing.T) {
	cases := map[string][]link.Key{
		"arn:aws:acm:us-east-1:123456789012:certificate/abc": {
			{Kind: link.KindAWSARN, Value: "arn:aws:acm:us-east-1:123456789012:certificate/abc"},
		},
		"  SG-0123456789ABCDEF0 ": {
			{Kind: link.KindAWSVPCID, Value: "sg-0123456789abcdef0"},
		},
		"Web-1.US-East-1.ELB.amazonaws.com": {
			{
				Kind:  link.KindAWSELBDNS,
				Value: "web-1.us-east-1.elb.amazonaws.com",
			}, {Kind: link.KindDNSName, Value: "web-1.us-east-1.elb.amazonaws.com"},
		},
		"192.0.2.10":                  {{Kind: link.KindIPAddress, Value: "192.0.2.10"}},
		"123456789012":                {{Kind: link.KindAWSAccount, Value: "123456789012"}},
		"https://Api.Example.com:443": {{Kind: link.KindHTTPOrigin, Value: "https://api.example.com"}},
		"nginx@" + digestText:         {{Kind: link.KindOCIDigest, Value: digestText}},
		"web":                         nil,
		"two words":                   nil,
		"":                            nil,
	}
	for text, want := range cases {
		assert.Equal(t, want, link.ParseIdentifier(text), text)
	}
}

func TestAKindThatAcceptsAnyTextSaysNothingOfAWord(t *testing.T) {
	loose, err := link.NewKind(
		"acme",
		link.KindSpec{Name: "acme.serial", Form: link.FormExact, Cardinality: link.Exclusive, Strength: link.Strong},
	)
	require.NoError(t, err)
	shaped, err := link.NewKind(
		"acme",
		link.KindSpec{
			Name:        "acme.vol",
			Form:        link.FormHex,
			Prefix:      "vol-",
			Cardinality: link.Exclusive,
			Strength:    link.Strong,
		},
	)
	require.NoError(t, err)
	table, err := link.Core().With(loose, shaped)
	require.NoError(t, err)

	assert.Empty(t, table.ParseIdentifier("web"))
	assert.Equal(t, []link.Key{{Kind: "acme.vol", Value: "vol-0a1b"}}, table.ParseIdentifier("VOL-0A1B"))
	assert.Empty(t, link.ParseIdentifier("VOL-0A1B"), "the core table does not know the kinds of a plugin")
}

func BenchmarkExtractAnIngress(b *testing.B) {
	e, err := link.NewExtractor(link.Core(), ingressKeys())
	require.NoError(b, err)
	body := []byte(ingress)
	keys := make([]link.Key, 0, link.MaxKeysPerResource)
	b.ReportAllocs()
	for range b.N {
		keys = e.Extract(body, keys[:0], nil)
	}
}
