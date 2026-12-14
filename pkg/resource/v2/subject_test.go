package resourcev2_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func subjectOf(incarnation *string, part *resourcev2.Part) resourcev2.Subject {
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "authority-1", Type: "k8s:/pods", ID: "web-0",
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
			},
			Incarnation: incarnation,
		},
		Part: part,
	}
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.subject)
			require.NoError(t, err)
			require.Equal(t, tc.want, string(encoded))

			var decoded resourcev2.Subject
			require.NoError(t, json.Unmarshal(encoded, &decoded))
			require.Equal(t, tc.subject, decoded)

			// The part and the incarnation narrow the subject; the key is the address alone.
			key, err := resourcev2.AddressKey(tc.subject.Reference.Address)
			require.NoError(t, err)
			decodedKey, err := resourcev2.AddressKey(decoded.Reference.Address)
			require.NoError(t, err)
			require.Equal(t, key, decodedKey)
		})
	}
}

func TestSubjectPartIsOpaqueText(t *testing.T) {
	part := &resourcev2.Part{Kind: "init/container", Name: " 雪/e\u0301 \"<&>\" \u2028 "}
	encoded, err := json.Marshal(subjectOf(nil, part))
	require.NoError(t, err)
	var decoded resourcev2.Subject
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, part, decoded.Part)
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
}
