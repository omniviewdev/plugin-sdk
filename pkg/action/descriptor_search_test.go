package action_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

func words(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "word" + strings.Repeat("a", i)
	}
	return out
}

func agentOptIn() *action.Presentation {
	return &action.Presentation{Agent: new(true)}
}

func keywords(w ...string) func(*action.Descriptor) {
	return func(d *action.Descriptor) { d.Keywords = w }
}
func label(s string) func(*action.Descriptor) { return func(d *action.Descriptor) { d.Label = s } }
func description(s string) func(*action.Descriptor) {
	return func(d *action.Descriptor) { d.Description = s }
}

const (
	refuseCount    = "at most 8 keywords"
	refuseLength   = "keyword must be 1 to 32 characters"
	refuseWord     = "keyword must be one word"
	refuseSentence = "first sentence of the description"
	refuseAgent    = "agent action requires a description"
)

func TestValidateDescriptorSearchMetadata(t *testing.T) {
	sentence := func(n int) string { return strings.Repeat("a", n-1) + "." }
	for _, tc := range []struct {
		name    string
		mutate  func(*action.Descriptor)
		refusal string // A fragment of the error, or empty for a descriptor that is admitted.
	}{
		{"no keywords", func(*action.Descriptor) {}, ""},
		{"empty keyword list", keywords(), ""},
		{"one keyword", keywords("replicas"), ""},
		{"digits and punctuation", keywords("k8s", "re-start", "a_b", "v1.2"), ""},
		{"eight keywords", keywords(words(8)...), ""},
		{"nine keywords", keywords(words(9)...), refuseCount},
		{"32-rune keyword", keywords(strings.Repeat("é", 32)), ""},
		{"33-rune keyword", keywords(strings.Repeat("é", 33)), refuseLength},
		{"empty keyword", keywords(""), refuseLength},
		{"capitalised keyword", keywords("Scale"), "keyword must be lowercase"},
		{"keyword with a space", keywords("two words"), refuseWord},
		{"keyword with a tab", keywords("two\twords"), refuseWord},
		{"keyword with a no-break space", keywords("two\u00a0words"), refuseWord},
		{"keyword with a control character", keywords("bell\a"), refuseWord},
		{"keyword that is not UTF-8", keywords("\xff"), "invalid UTF-8"},
		{"duplicate keyword", keywords("scale", "resize", "scale"), "duplicate keyword"},

		{"64-rune label", label(strings.Repeat("é", 64)), ""},
		{"65-rune label", label(strings.Repeat("é", 65)), "label is longer than 64 characters"},
		{"1,024-rune description", func(d *action.Descriptor) {
			d.Description = sentence(160) + " " + strings.Repeat("é", 1024-161)
		}, ""},
		{"1,025-rune description", func(d *action.Descriptor) {
			d.Description = sentence(160) + " " + strings.Repeat("é", 1025-161)
		}, "description is longer than 1,024 characters"},
		{"160-rune first sentence", description(sentence(160) + " More text."), ""},
		{"161-rune first sentence", description(sentence(161) + " More text."), refuseSentence},
		{"long second sentence", description("Short. " + sentence(900)), ""},
		{"161 runes and no stop", description(strings.Repeat("é", 161)), refuseSentence},
		{"stop inside a word does not end the sentence", description(
			strings.Repeat("a", 100) + "." + strings.Repeat("b", 100)), refuseSentence},

		{"agent connection action without a description", func(d *action.Descriptor) {
			d.Scope, d.Presentation = action.ScopeConnection, agentOptIn()
		}, refuseAgent},
		{"agent connection action with a blank description", func(d *action.Descriptor) {
			d.Scope, d.Presentation, d.Description = action.ScopeConnection, agentOptIn(), " \t"
		}, refuseAgent},
		{"agent plugin action without a description", func(d *action.Descriptor) {
			d.Scope, d.Presentation = action.ScopePlugin, agentOptIn()
		}, refuseAgent},
		{"agent connection action with a description", func(d *action.Descriptor) {
			d.Scope, d.Presentation, d.Description = action.ScopeConnection, agentOptIn(), "Lists the nodes."
		}, ""},
		{"connection action that opts out of agents without a description", func(d *action.Descriptor) {
			d.Scope, d.Presentation = action.ScopeConnection, &action.Presentation{Agent: new(false)}
		}, ""},
		{"connection action with no agent hint and no description", func(d *action.Descriptor) {
			d.Scope, d.Presentation = action.ScopeConnection, &action.Presentation{Primary: true}
		}, ""},
		{"agent instance action without a description", func(d *action.Descriptor) {
			d.Presentation = agentOptIn()
		}, ""},
		{"agent type action without a description", func(d *action.Descriptor) {
			d.Scope, d.Presentation = action.ScopeType, agentOptIn()
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			tc.mutate(&d)
			err := action.Validate(d)
			catalogErr := action.ValidateCatalog([]action.Descriptor{d})
			_, digestErr := action.DescriptorDigest(d)
			_, sizeErr := action.DescriptorJSONSize(d)
			raw, marshalErr := json.Marshal(d)
			require.NoError(t, marshalErr)
			var decoded action.Descriptor
			decodeErr := json.Unmarshal(raw, &decoded)
			if tc.refusal != "" {
				require.ErrorContains(t, err, tc.refusal)
				require.ErrorContains(t, catalogErr, tc.refusal)
				require.Error(t, digestErr)
				require.Error(t, sizeErr)
				// json.Marshal replaces invalid bytes, so the text it decodes is valid.
				if !strings.Contains(tc.refusal, "UTF-8") {
					require.Error(t, decodeErr, "the strict decoder runs the same rules")
				}
				return
			}
			require.NoError(t, err)
			require.NoError(t, catalogErr)
			require.NoError(t, digestErr)
			require.NoError(t, sizeErr)
			require.NoError(t, decodeErr)
			if len(d.Keywords) != 0 {
				require.Equal(t, d, decoded)
			}
		})
	}
}

func TestFirstSentence(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", ""},
		{"no stop", "Lists the nodes", "Lists the nodes"},
		{"period and space", "Lists the nodes. Then more.", "Lists the nodes."},
		{"exclamation", "Stop now! Really.", "Stop now!"},
		{"question", "Which one? That one.", "Which one?"},
		{"stop at the end", "Lists the nodes.", "Lists the nodes."},
		{"stop then newline", "Lists the nodes.\nMore.", "Lists the nodes."},
		{"stop then tab", "Lists.\tMore.", "Lists."},
		{"stop then no-break space", "Lists.\u00a0More.", "Lists."},
		{"stop inside a word", "Reads v1.2 of the file. More.", "Reads v1.2 of the file."},
		{"abbreviation ends the sentence", "Use e.g. this one. More.", "Use e.g."},
		{"stop before a closing quote", `Say "done." Then wait.`, `Say "done." Then wait.`},
		{"several stops in a row", "Wait... what? Fine.", "Wait..."},
		{"stops before the last one are not followed by space", "Wait..what? Fine.", "Wait..what?"},
		{"leading space is kept", "  Lists. More.", "  Lists."},
		{"multibyte text", "Liste les næuds. Suite.", "Liste les næuds."},
		{"invalid UTF-8 before the stop", "a\xffb. c", "a\xffb."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, action.FirstSentence(tc.in))
		})
	}
}

// A descriptor that declares no keywords emits no member, so the bytes, the size and the digest it had before the
// member existed hold: TestDescriptorWithoutPreviewKeepsItsDigest pins the digests of the first golden file.
func TestDescriptorWithoutKeywordsEmitsNoMember(t *testing.T) {
	for _, file := range []string{
		"testdata/descriptors.json", "testdata/descriptors_preview.json", "testdata/descriptors_follows.json",
		"testdata/descriptors_provider.json",
	} {
		golden, err := os.ReadFile(file)
		require.NoError(t, err)
		var decoded []action.Descriptor
		require.NoError(t, json.Unmarshal(golden, &decoded))
		require.NotEmpty(t, decoded)
		for _, d := range decoded {
			require.Empty(t, d.Keywords, d.ID)
			encoded, marshalErr := json.Marshal(d)
			require.NoError(t, marshalErr)
			require.NotContains(t, string(encoded), `"keywords"`, d.ID)
		}
	}
}

func TestDescriptorKeywordsAreTheDeclarationAndPartOfThePin(t *testing.T) {
	d := validDescriptor()
	plain, err := action.DescriptorDigest(d)
	require.NoError(t, err)
	plainSize, err := action.DescriptorJSONSize(d)
	require.NoError(t, err)

	d.Keywords = []string{"replicas", "resize"}
	digest, err := action.DescriptorDigest(d)
	require.NoError(t, err)
	require.NotEqual(t, plain, digest, "a keyword is part of the pin")
	reordered := d.Clone()
	reordered.Keywords = []string{"resize", "replicas"}
	other, err := action.DescriptorDigest(reordered)
	require.NoError(t, err)
	require.NotEqual(t, digest, other, "nothing sorts or folds the declaration")

	raw, err := json.Marshal(d)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"keywords":["replicas","resize"]`)
	size, err := action.DescriptorJSONSize(d)
	require.NoError(t, err)
	require.Len(t, raw, size, "the footprint counts the keywords")
	require.Greater(t, size, plainSize)

	var decoded action.Descriptor
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, d, decoded)
	back, err := action.DescriptorDigest(decoded)
	require.NoError(t, err)
	require.Equal(t, digest, back)

	clone := d.Clone()
	clone.Keywords[0] = "changed"
	require.Equal(t, "replicas", d.Keywords[0], "Clone owns the keywords")
}

func TestDescriptorKeywordsDecode(t *testing.T) {
	member := func(body string) string {
		return `{"id":"a","scope":"instance","streaming":false,"effect":"read",` + body + `}`
	}
	var ok action.Descriptor
	require.NoError(t, json.Unmarshal([]byte(member(`"keywords":["scale","resize"]`)), &ok))
	require.Equal(t, []string{"scale", "resize"}, ok.Keywords)

	for _, tc := range []struct{ name, raw string }{
		{"unknown member beside keywords", member(`"keywords":["scale"],"keyword":["x"]`)},
		{"case of the member", member(`"Keywords":["scale"]`)},
		{"null keywords", member(`"keywords":null`)},
		{"keywords is a string", member(`"keywords":"scale"`)},
		{"null keyword", member(`"keywords":[null]`)},
		{"numeric keyword", member(`"keywords":[1]`)},
		{"duplicate member", member(`"keywords":["a"],"keywords":["b"]`)},
		{"capitalised keyword", member(`"keywords":["Scale"]`)},
		{"keyword with a space", member(`"keywords":["two words"]`)},
		{"nine keywords", member(`"keywords":["a","b","c","d","e","f","g","h","i"]`)},
		{"duplicate keyword", member(`"keywords":["a","a"]`)},
		{"label over 64", member(`"label":"` + strings.Repeat("l", 65) + `"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d action.Descriptor
			require.Error(t, json.Unmarshal([]byte(tc.raw), &d))
			require.Equal(t, action.Descriptor{}, d, "a refused descriptor leaves the target unchanged")
		})
	}
}
