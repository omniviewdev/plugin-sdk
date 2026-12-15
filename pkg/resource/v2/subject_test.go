package resourcev2_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func subjectOf(incarnation *string, part *resourcev2.Part) resourcev2.Subject {
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "authority-1", Type: "k8s:/pods", ID: "web-0",
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
			},
			Incarnation: incarnation,
		},
		Part: part,
	}
}

// connectionWide is a subject that names the connection and no resource.
func connectionWide() resourcev2.Subject {
	return resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: "prod"}}
}

const (
	subjectRouteJSON   = `"route":{"connection":"prod"}`
	subjectAddressJSON = `"address":{"provider":"kubernetes","authority":"authority-1","type":"k8s:/pods",` +
		`"scope":[{"dimension":"namespace","value":"default"}],"id":"web-0"}`
)

func TestSubjectJSONRoundTrip(t *testing.T) {
	incarnation := "uid-7"
	container := &resourcev2.Part{Kind: "container", Name: "app"}
	for _, tc := range []struct {
		name    string
		subject resourcev2.Subject
		want    string
	}{
		{
			name:    "the whole resource has no part",
			subject: subjectOf(nil, nil),
			want:    `{` + subjectRouteJSON + `,"reference":{` + subjectAddressJSON + `}}`,
		},
		{
			name:    "the whole resource with an incarnation",
			subject: subjectOf(&incarnation, nil),
			want:    `{` + subjectRouteJSON + `,"reference":{` + subjectAddressJSON + `,"incarnation":"uid-7"}}`,
		},
		{
			name:    "a part",
			subject: subjectOf(nil, container),
			want: `{` + subjectRouteJSON + `,"reference":{` + subjectAddressJSON + `},` +
				`"part":{"kind":"container","name":"app"}}`,
		},
		{
			name:    "a part with an incarnation",
			subject: subjectOf(&incarnation, container),
			want: `{` + subjectRouteJSON + `,"reference":{` + subjectAddressJSON + `,"incarnation":"uid-7"},` +
				`"part":{"kind":"container","name":"app"}}`,
		},
		{
			name:    "the connection and no resource has no reference member",
			subject: connectionWide(),
			want:    `{` + subjectRouteJSON + `}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.subject)
			require.NoError(t, err)
			require.Equal(t, tc.want, string(encoded))

			var decoded resourcev2.Subject
			require.NoError(t, json.Unmarshal(encoded, &decoded))
			require.Equal(t, tc.subject, decoded)
			require.Equal(t, tc.subject.IsConnectionWide(), decoded.IsConnectionWide())
			if tc.subject.IsConnectionWide() {
				return
			}

			// The part and the incarnation narrow the subject; the key is the address alone.
			key, err := resourcev2.AddressKey(tc.subject.Reference.Address)
			require.NoError(t, err)
			decodedKey, err := resourcev2.AddressKey(decoded.Reference.Address)
			require.NoError(t, err)
			require.Equal(t, key, decodedKey)
		})
	}
}

func TestConnectionWideSubjectHasNoReference(t *testing.T) {
	require.True(t, connectionWide().IsConnectionWide())
	require.False(t, subjectOf(nil, nil).IsConnectionWide())
	require.False(t, subjectOf(nil, &resourcev2.Part{Kind: "container", Name: "app"}).IsConnectionWide())

	encoded, err := json.Marshal(connectionWide())
	require.NoError(t, err)
	var members map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &members))
	require.Contains(t, members, "route")
	require.NotContains(t, members, "reference", "a connection-wide subject writes no reference member, not a null one")
	require.NotContains(t, members, "part")

	var decoded resourcev2.Subject
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Nil(t, decoded.Reference)
	require.True(t, decoded.IsConnectionWide())
}

func TestSubjectPartIsOpaqueText(t *testing.T) {
	part := &resourcev2.Part{Kind: "init/container", Name: " 雪/e\u0301 \"<&>\" \u2028 "}
	subject := subjectOf(nil, part)
	encoded, err := json.Marshal(subject)
	require.NoError(t, err)
	var decoded resourcev2.Subject
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, part, decoded.Part)
	require.NoError(t, resourcev2.ValidateSubject(subject), "the SDK holds part text to a bound, not to a grammar")
}

// TestSubjectEmbedsIntoAFlatObject holds the SDK to what a host relies on: a type that embeds Subject keeps its own
// members in the same JSON object, which a MarshalJSON or UnmarshalJSON method on Subject would break.
func TestSubjectEmbedsIntoAFlatObject(t *testing.T) {
	type located struct {
		PluginID string `json:"pluginId"`
		resourcev2.Subject
		AddressKey string `json:"addressKey"`
	}
	incarnation := "uid-7"
	original := located{
		PluginID:   "kubernetes",
		Subject:    subjectOf(&incarnation, &resourcev2.Part{Kind: "container", Name: "app"}),
		AddressKey: "key",
	}

	encoded, err := json.Marshal(original)
	require.NoError(t, err)
	require.JSONEq(t, `{"pluginId":"kubernetes",`+subjectRouteJSON+`,"reference":{`+subjectAddressJSON+
		`,"incarnation":"uid-7"},"part":{"kind":"container","name":"app"},"addressKey":"key"}`, string(encoded))

	var decoded located
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, original, decoded)

	// A connection-wide subject keeps the flat object too, with no reference and no key to carry.
	wide := located{PluginID: "prometheus", Subject: connectionWide()}
	encoded, err = json.Marshal(wide)
	require.NoError(t, err)
	require.JSONEq(t, `{"pluginId":"prometheus",`+subjectRouteJSON+`,"addressKey":""}`, string(encoded))

	var decodedWide located
	require.NoError(t, json.Unmarshal(encoded, &decodedWide))
	require.Equal(t, wide, decodedWide)
}

func TestValidateSubjectAccepts(t *testing.T) {
	incarnation := "uid-7"
	atTheBound := strings.Repeat("k", resourcev2.MaxPartTextBytes)
	// A multi-byte character counts its bytes, not itself: 85 of three bytes and one of one fill the bound.
	multiByteAtTheBound := strings.Repeat("雪", (resourcev2.MaxPartTextBytes-1)/3) + "x"
	require.Len(t, multiByteAtTheBound, resourcev2.MaxPartTextBytes)
	for _, tc := range []struct {
		name    string
		subject resourcev2.Subject
	}{
		{"the whole resource", subjectOf(nil, nil)},
		{"the whole resource with an incarnation", subjectOf(&incarnation, nil)},
		{"a part", subjectOf(nil, &resourcev2.Part{Kind: "container", Name: "app"})},
		{"the connection and no resource", connectionWide()},
		{"part text at the bound", subjectOf(nil, &resourcev2.Part{Kind: atTheBound, Name: atTheBound})},
		{"part text of multi-byte characters at the bound",
			subjectOf(nil, &resourcev2.Part{Kind: multiByteAtTheBound, Name: multiByteAtTheBound})},
		{"part text of one byte", subjectOf(nil, &resourcev2.Part{Kind: "k", Name: "n"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, resourcev2.ValidateSubject(tc.subject))
		})
	}
}

// sentinel marks every text of a subject that a refusal could quote. A refusal that holds it quoted what it refused.
const sentinel = "sentinel"

func sentinelSubject() resourcev2.Subject {
	subject := subjectOf(nil, &resourcev2.Part{Kind: sentinel + "-kind", Name: sentinel + "-name"})
	subject.Route.Connection = sentinel + "-route"
	subject.Reference.Address.ID = sentinel + "-id"
	return subject
}

// textOf returns a text of the given length in bytes that starts with the sentinel.
func textOf(length int) string { return sentinel + strings.Repeat("s", length-len(sentinel)) }

func TestValidateSubjectRefuses(t *testing.T) {
	const invalid, limit = "INVALID_REQUEST", "RESOURCE_LIMIT"
	empty := ""
	for _, tc := range []struct {
		name   string
		code   string
		mutate func(*resourcev2.Subject)
	}{
		{"an empty route", invalid, func(s *resourcev2.Subject) { s.Route.Connection = "" }},
		{"a route that is not UTF-8", invalid, func(s *resourcev2.Subject) { s.Route.Connection = sentinel + "\xff" }},
		{"an empty route on a connection-wide subject", invalid, func(s *resourcev2.Subject) {
			s.Reference, s.Part = nil, nil
			s.Route.Connection = ""
		}},
		{"a reference with an empty id", invalid, func(s *resourcev2.Subject) { s.Reference.Address.ID = "" }},
		{"a reference with an address that is not UTF-8", invalid, func(s *resourcev2.Subject) {
			s.Reference.Address.Provider = sentinel + "\xff"
		}},
		{"a reference with the same dimension twice", invalid, func(s *resourcev2.Subject) {
			s.Reference.Address.Scope = []resourcev2.ScopeEntry{
				{Dimension: "namespace", Value: sentinel + "-a"}, {Dimension: "namespace", Value: sentinel + "-b"},
			}
		}},
		{"a reference with an empty incarnation", invalid, func(s *resourcev2.Subject) {
			s.Reference.Incarnation = &empty
		}},
		{"a part with no resource", invalid, func(s *resourcev2.Subject) { s.Reference = nil }},
		{"a part with an empty kind", invalid, func(s *resourcev2.Subject) { s.Part.Kind = "" }},
		{"a part with an empty name", invalid, func(s *resourcev2.Subject) { s.Part.Name = "" }},
		{"a part with a kind that is not UTF-8", invalid, func(s *resourcev2.Subject) {
			s.Part.Kind = sentinel + "\xff"
		}},
		{"a part with a name that is not UTF-8", invalid, func(s *resourcev2.Subject) {
			s.Part.Name = sentinel + "\xc3"
		}},
		{"a part with a kind over the bound", limit, func(s *resourcev2.Subject) {
			s.Part.Kind = textOf(resourcev2.MaxPartTextBytes + 1)
		}},
		{"a part with a name over the bound", limit, func(s *resourcev2.Subject) {
			s.Part.Name = textOf(resourcev2.MaxPartTextBytes + 1)
		}},
		{"a part with a kind far over the bound that is not UTF-8", limit, func(s *resourcev2.Subject) {
			s.Part.Kind = textOf(resourcev2.MaxPartTextBytes*64) + "\xff"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := sentinelSubject()
			require.NoError(t, resourcev2.ValidateSubject(subject), "the subject is valid before it is broken")
			tc.mutate(&subject)

			err := resourcev2.ValidateSubject(subject)
			require.Error(t, err)
			require.Equal(t, tc.code, resourcev2.ErrorCode(err))
			require.NotContains(t, err.Error(), sentinel, "an error never contains the text it refuses")
		})
	}
}
