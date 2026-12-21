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

// The keywords are new, so a host refuses a descriptor that breaks their rules as well as an author does.
func TestValidateDescriptorKeywords(t *testing.T) {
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
		{"keyword with a right-to-left mark", keywords("ab\u200fc"), refuseWord},
		{"keyword with a left-to-right mark", keywords("ab\u200ec"), refuseWord},
		{"keyword with an Arabic letter mark", keywords("ab\u061cc"), refuseWord},
		{"keyword with a bidi embedding", keywords("ab\u202ac"), refuseWord},
		{"keyword with a bidi override", keywords("ab\u202ec"), refuseWord},
		{"keyword with a bidi isolate", keywords("ab\u2066c"), refuseWord},
		{"keyword with a pop isolate", keywords("ab\u2069c"), refuseWord},
		{"keyword with a zero-width joiner", keywords("ab\u200dc"), refuseWord},
		{"keyword that is not UTF-8", keywords("\xff"), "invalid UTF-8"},
		{"duplicate keyword", keywords("scale", "resize", "scale"), "duplicate keyword"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			tc.mutate(&d)
			raw, marshalErr := json.Marshal(d)
			require.NoError(t, marshalErr)
			var decoded action.Descriptor
			decodeErr := json.Unmarshal(raw, &decoded)
			for name, err := range map[string]error{
				"Validate":              action.Validate(d),
				"ValidateCatalog":       action.ValidateCatalog([]action.Descriptor{d}),
				"ValidateAuthored":      action.ValidateAuthored(d),
				"ValidateAuthoredCatal": action.ValidateAuthoredCatalog([]action.Descriptor{d}),
				"DescriptorDigest":      digestError(d),
				"DescriptorJSONSize":    sizeError(d),
			} {
				if tc.refusal == "" {
					require.NoError(t, err, name)
				} else {
					require.ErrorContains(t, err, tc.refusal, name)
				}
			}
			if tc.refusal == "" {
				require.NoError(t, decodeErr)
				if len(d.Keywords) != 0 {
					require.Equal(t, d, decoded)
				}
				return
			}
			// json.Marshal replaces invalid bytes, so the text it decodes is valid.
			if !strings.Contains(tc.refusal, "UTF-8") {
				require.Error(t, decodeErr, "the strict decoder runs the same rules")
			}
		})
	}
}

func digestError(d action.Descriptor) error {
	_, err := action.DescriptorDigest(d)
	return err
}

func sizeError(d action.Descriptor) error {
	_, err := action.DescriptorJSONSize(d)
	return err
}

// The label, the description and the agent rule are limits on members that already existed. An author meets them when
// a plugin built on this SDK declares or registers the action (ValidateAuthored). A host admits what a plugin built on
// an older SDK sent as it always has: Validate, ValidateCatalog, DescriptorDigest, DescriptorJSONSize and the strict
// decoder keep the limits of SDK v0.58.0 for them.
func TestAuthoringRulesAreNotAdmissionRules(t *testing.T) {
	sentence := func(n int) string { return strings.Repeat("a", n-1) + "." }
	for _, tc := range []struct {
		name    string
		mutate  func(*action.Descriptor)
		refusal string // A fragment of the authoring error, or empty for a descriptor that is admitted by both.
	}{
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
		{"310-rune first sentence", description(sentence(310) + " More text."), refuseSentence},
		{"2,000-byte description", description(sentence(160) + " " + strings.Repeat("b", 2000-161)),
			"description is longer than 1,024 characters"},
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
			raw, marshalErr := json.Marshal(d)
			require.NoError(t, marshalErr)
			var decoded action.Descriptor
			require.NoError(t, json.Unmarshal(raw, &decoded), "the strict decoder admits what v0.58.0 admitted")
			require.Equal(t, d, decoded)
			require.NoError(t, action.Validate(d))
			require.NoError(t, action.ValidateCatalog([]action.Descriptor{d}))
			require.NoError(t, digestError(d))
			require.NoError(t, sizeError(d))
			if tc.refusal == "" {
				require.NoError(t, action.ValidateAuthored(d))
				require.NoError(t, action.ValidateAuthoredCatalog([]action.Descriptor{d}))
				return
			}
			require.ErrorContains(t, action.ValidateAuthored(d), tc.refusal)
			require.ErrorContains(t, action.ValidateAuthoredCatalog([]action.Descriptor{d}), tc.refusal)
			other := validDescriptor()
			other.ID = "other"
			require.ErrorContains(t, action.ValidateAuthoredCatalog([]action.Descriptor{other, d}), tc.refusal)
		})
	}
}

// A descriptor of a plugin built on SDK v0.58.0 keeps the digest and the size it had there, however long its text is.
// The values are those of SDK v0.58.0 for the same declarations.
func TestLegacyDescriptorsKeepTheirDigest(t *testing.T) {
	sentence := strings.Repeat("a", 309) + "."
	long := sentence + " " + strings.Repeat("b", 2000-len(sentence)-1)
	for _, want := range []struct {
		d      action.Descriptor
		digest string
		size   int
	}{
		{
			action.Descriptor{
				ID: "inspect", Label: strings.Repeat("L", 80), Description: long,
				Scope: action.ScopeConnection, Effect: action.EffectRead, Presentation: agentOptIn(),
			},
			"bd43efdd00f98ebdd4e01790a9045d14d74b4bd4737f873e16d1409b821337e7", 2219,
		},
		{
			action.Descriptor{
				ID: "bare-agent", Label: "Bare", Scope: action.ScopePlugin, Effect: action.EffectRead,
				Presentation: agentOptIn(),
			},
			"dddce835573c3966a3097205454d9023573d52603eb6338b62c04d24ef11151e", 142,
		},
	} {
		digest, err := action.DescriptorDigest(want.d)
		require.NoError(t, err)
		require.Equal(t, want.digest, digest, want.d.ID)
		size, err := action.DescriptorJSONSize(want.d)
		require.NoError(t, err)
		require.Equal(t, want.size, size, want.d.ID)
		require.Error(t, action.ValidateAuthored(want.d), "an author is held to the new limits: %s", want.d.ID)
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
		{"keyword with a bidi mark", member(`"keywords":["a\u202eb"]`)},
		{"keyword list of a million words", member(`"keywords":[` + strings.Repeat(`"a",`, 1<<20) + `"a"]`)},
		{"a keyword of a million characters", member(`"keywords":["` + strings.Repeat("a", 1<<20) + `"]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d action.Descriptor
			require.Error(t, json.Unmarshal([]byte(tc.raw), &d))
			require.Equal(t, action.Descriptor{}, d, "a refused descriptor leaves the target unchanged")
		})
	}
}
