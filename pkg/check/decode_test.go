package check_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// sentinel stands for a value of a plugin's file. No refusal may contain it.
const sentinel = "private-value"

const basePack = `schema: omniview.checks/v1
checks:
  - id: example/widget.failed
    version: 1.0.0
    title: Widget failed
    category: reliability
    severity: warning
    maturity: stable
    target: {provider: demo, type: widget}
    params:
      state:
        schema: {type: string}
        default: failed
    when: self.facts.status == params.state
`

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return data
}

// writeJSON writes v as the golden file does: indented by two spaces, with no escaping of < > and &.
func writeJSON(t *testing.T, v any) string {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	require.NoError(t, encoder.Encode(v))
	return out.String()
}

// Every member of a pack that this package knows is in testdata/pack.yaml, so a member that DecodePack lost, or that a
// tag misspells, shows as a difference from the golden file.
func TestDecodePackReadsEveryMemberOfAPack(t *testing.T) {
	pack, err := check.DecodePack(readTestdata(t, "pack.yaml"))
	require.NoError(t, err)
	require.Equal(t, string(readTestdata(t, "pack.json")), writeJSON(t, pack))
}

// JSON is YAML, so the golden file is a pack too, and it is the same pack.
func TestDecodePackReadsJSONAsTheSamePack(t *testing.T) {
	fromYAML, err := check.DecodePack(readTestdata(t, "pack.yaml"))
	require.NoError(t, err)
	fromJSON, err := check.DecodePack(readTestdata(t, "pack.json"))
	require.NoError(t, err)
	require.Len(t, fromYAML.Checks, 2)
	require.Equal(t, fromYAML, fromJSON)
}

func TestAPackWrittenAsYAMLAndAsJSONDecodesToWhatItWas(t *testing.T) {
	want, err := check.DecodePack(readTestdata(t, "pack.yaml"))
	require.NoError(t, err)
	require.Len(t, want.Checks, 2)

	asYAML, err := yaml.Marshal(want)
	require.NoError(t, err)
	got, err := check.DecodePack(asYAML)
	require.NoError(t, err)
	require.Equal(t, want, got)

	asJSON, err := json.Marshal(want)
	require.NoError(t, err)
	got = check.Pack{}
	decoder := json.NewDecoder(bytes.NewReader(asJSON))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&got))
	require.Equal(t, want, got)
}

func TestABaseDecodes(t *testing.T) {
	pack, err := check.DecodePack([]byte(basePack))
	require.NoError(t, err)
	require.Len(t, pack.Checks, 1)
	require.Equal(t, "example/widget.failed", pack.Checks[0].ID)
}

func withBindings(text string) string {
	return strings.Replace(basePack, "    when:", text+"    when:", 1)
}

func TestABindingHoldsExactlyOneKind(t *testing.T) {
	const related = "related: {follow: [{rel: owns, dir: in}]}"
	const history = "history: {of: self, field: spec.replicas, window: 1h, kind: count}"
	for name, tc := range map[string]struct{ binding, message string }{
		"none": {"{}", ""},
		"two":  {"{" + related + ", " + history + "}", ""},
		"one":  {"{" + related + "}", "ok"},
	} {
		t.Run(name, func(t *testing.T) {
			text := withBindings("    bind:\n      b: " + tc.binding + "\n")
			pack, err := check.DecodePack([]byte(text))
			if tc.message == "ok" {
				require.NoError(t, err)
				require.Len(t, pack.Checks, 1)
				kind, ok := pack.Checks[0].Bind["b"].Kind()
				require.True(t, ok)
				require.Equal(t, check.KindRelated, kind)
				return
			}
			require.EqualError(t, err, "line 15: checks[0].bind.*: "+
				"a binding declares exactly one of related, history, metric, events, findings, detector")
			require.Empty(t, pack.Checks)
		})
	}
}

func TestABindingHoldsExactlyOneKindInJSONToo(t *testing.T) {
	var binding check.Binding
	require.ErrorContains(t, json.Unmarshal([]byte(`{}`), &binding), "exactly one of")
	require.ErrorContains(t, json.Unmarshal([]byte(
		`{"detector":{"name":"a"},"metric":{"signal":"b"}}`), &binding), "exactly one of")
	require.Error(t, json.Unmarshal([]byte(`{"detector":{"name":"a","other":1}}`), &binding))
	require.NoError(t, json.Unmarshal([]byte(`{"detector":{"name":"a"}}`), &binding))
	require.Equal(t, "a", binding.Detector.Name)
}

func TestKindsAreTheSixDeclarations(t *testing.T) {
	require.Equal(t, []check.Kind{
		check.KindRelated, check.KindHistory, check.KindMetric, check.KindEvents, check.KindFindings, check.KindDetector,
	}, check.Kinds())
	for _, kind := range check.Kinds() {
		require.True(t, kind.Valid(), kind)
	}
	require.False(t, check.Kind("").Valid())
	require.False(t, check.Kind("other").Valid())
}

// A decoder that refuses unknown members refuses them at every depth, inside a binding and inside a fix too.
func TestDecodePackRefusesAMemberThatNoTypeHas(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"target": {
			strings.Replace(basePack, "type: widget}", "type: widget, "+sentinel+": text}", 1),
			"line 9: checks[0].target: a member is unknown, repeated or of the wrong type",
		},
		"param": {
			strings.Replace(basePack, "default: failed", "default: failed\n        "+sentinel+": text", 1),
			"line 14: checks[0].params.*: a member is unknown, repeated or of the wrong type",
		},
		"binding": {
			withBindings("    bind:\n      b:\n        detector: {name: a}\n        " + sentinel + ": text\n"),
			"line 17: checks[0].bind.*: a member is unknown, repeated or of the wrong type",
		},
		"inside a binding": {
			withBindings("    bind:\n      b:\n        detector: {name: a, " + sentinel + ": text}\n"),
			"line 16: checks[0].bind.*.detector: a member is unknown, repeated or of the wrong type",
		},
		"hop": {
			withBindings("    bind:\n      b: {related: {follow: [{rel: a, dir: in, " + sentinel + ": b}]}}\n"),
			"line 15: checks[0].bind.*.related.follow[0]: a member is unknown, repeated or of the wrong type",
		},
		"fix": {
			withBindings("    fixes:\n      - id: a\n        steps: docs/a.md\n        " + sentinel + ": text\n"),
			"line 17: checks[0].fixes[0]: a member is unknown, repeated or of the wrong type",
		},
		"check": {
			strings.Replace(basePack, "    when:", "    "+sentinel+": text\n    when:", 1),
			"line 14: checks[0]: a member is unknown, repeated or of the wrong type",
		},
		"duplicate": {
			strings.Replace(basePack, "type: widget}", "type: widget, type: "+sentinel+"}", 1),
			"line 9: checks[0].target: a member is unknown, repeated or of the wrong type",
		},
		"wrong type": {
			strings.Replace(basePack, "severity: warning", "severity: ["+sentinel+"]", 1),
			"line 7: checks[0].severity: a member is unknown, repeated or of the wrong type",
		},
		"root": {
			sentinel + ": text\n" + basePack,
			"line 1: a member is unknown, repeated or of the wrong type",
		},
	} {
		t.Run(name, func(t *testing.T) {
			pack, err := check.DecodePack([]byte(tc.text))
			require.EqualError(t, err, tc.want)
			require.Empty(t, pack.Checks)
		})
	}
}

func TestDecodePackRefusesWhatCouldHideOrExpandAMember(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"anchor and alias": {
			strings.Replace(basePack, "provider: demo, type: widget", "provider: &"+sentinel+" demo, type: *"+sentinel, 1),
			"line 9: checks[0].target.provider: an anchor is not allowed",
		},
		"anchor": {
			strings.Replace(basePack, "type: widget}", "type: &"+sentinel+" widget}", 1),
			"line 9: checks[0].target.type: an anchor is not allowed",
		},
		"anchor of a default": {
			strings.Replace(basePack, "default: failed", "default: &"+sentinel+" failed", 1),
			"line 13: checks[0].params.*.default: an anchor is not allowed",
		},
		"tag": {
			strings.Replace(basePack, "type: widget}", "type: !"+sentinel+" widget}", 1),
			"line 9: checks[0].target.type: a tag is not allowed",
		},
		"alias of no anchor": {
			strings.Replace(basePack, "type: widget}", "type: *"+sentinel+"}", 1),
			"the check pack is not valid YAML",
		},
		"merge key": {
			strings.Replace(basePack, "type: widget}", "type: widget, <<: {type: "+sentinel+"}}", 1),
			"line 9: checks[0].target: a key is not a plain string",
		},
		"number key": {
			strings.Replace(basePack, "type: widget}", "type: widget, 7: "+sentinel+"}", 1),
			"line 9: checks[0].target: a key is not a plain string",
		},
		"null key": {
			strings.Replace(basePack, "type: widget}", "type: widget, ~: "+sentinel+"}", 1),
			"line 9: checks[0].target: a key is not a plain string",
		},
	} {
		t.Run(name, func(t *testing.T) {
			pack, err := check.DecodePack([]byte(tc.text))
			require.EqualError(t, err, tc.want)
			require.Empty(t, pack.Checks)
		})
	}
}

// A binding with no value is no binding, though the decoder of YAML gives it no chance to say so.
func TestDecodePackRefusesABindingWithNoValue(t *testing.T) {
	for _, value := range []string{"", " ~", " null"} {
		text := withBindings("    bind:\n      " + sentinel + ":" + value + "\n")
		pack, err := check.DecodePack([]byte(text))
		require.EqualError(t, err, "line 15: checks[0].bind.*: "+
			"a binding declares exactly one of related, history, metric, events, findings, detector", value)
		require.Empty(t, pack.Checks)
	}
}

func TestDecodePackRefusesWhatIsNotOneDocumentOfAMapping(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"second document":       {basePack + "---\n" + basePack, "a check pack must contain exactly one YAML document"},
		"empty second document": {basePack + "---\n", "a check pack must contain exactly one YAML document"},
		"malformed suffix":      {basePack + "---\n[" + sentinel, "a check pack must contain exactly one YAML document"},
		"empty":                 {"", "the check pack is empty"},
		"only a comment":        {"# " + sentinel + "\n", "the check pack is empty"},
		"a list":                {"- " + sentinel + "\n", "line 1: a check pack is a mapping"},
		"a scalar":              {sentinel + "\n", "line 1: a check pack is a mapping"},
		"not YAML":              {"{" + sentinel, "line 1: the check pack is not valid YAML"},
	} {
		t.Run(name, func(t *testing.T) {
			pack, err := check.DecodePack([]byte(tc.text))
			require.EqualError(t, err, tc.want)
			require.Empty(t, pack.Checks)
		})
	}
}

func TestDecodePackBoundsTheBytes(t *testing.T) {
	atLimit := basePack + "#" + strings.Repeat("x", check.MaxPackBytes-len(basePack)-1)
	require.Len(t, atLimit, check.MaxPackBytes)
	_, err := check.DecodePack([]byte(atLimit))
	require.NoError(t, err)

	_, err = check.DecodePack([]byte(atLimit + "x"))
	require.EqualError(t, err, "a check pack is at most 262144 bytes")
}

// nested is a default that is a list nested n deep. Its innermost list is n levels below the default.
func nested(n int) string {
	return strings.Repeat("[", n) + "0" + strings.Repeat("]", n)
}

func TestDecodePackBoundsTheDepth(t *testing.T) {
	// The document is depth 0, the pack 1, checks 2, a check 3, params 4, a param 5, so a default of n lists has its
	// innermost scalar at depth 6+n, and depth 32 is the deepest allowed.
	const deepest = check.MaxPackDepth - 6
	atLimit := strings.Replace(basePack, "default: failed", "default: "+nested(deepest), 1)
	_, err := check.DecodePack([]byte(atLimit))
	require.NoError(t, err)

	tooDeep := strings.Replace(basePack, "default: failed", "default: "+nested(deepest+1), 1)
	pack, err := check.DecodePack([]byte(tooDeep))
	require.ErrorContains(t, err, "line 13: checks[0].params.*.default[0]")
	require.ErrorContains(t, err, "oversized: nested deeper than 32 levels")
	require.NotContains(t, err.Error(), sentinel)
	require.Empty(t, pack.Checks)
}

func TestDecodePackBoundsTheChildrenOfANode(t *testing.T) {
	list := func(n int) string { return "[" + strings.Repeat("0,", n-1) + "0]" }
	atLimit := strings.Replace(basePack, "default: failed", "default: "+list(check.MaxPackChildren), 1)
	_, err := check.DecodePack([]byte(atLimit))
	require.NoError(t, err)

	tooMany := strings.Replace(basePack, "default: failed", "default: "+list(check.MaxPackChildren+1), 1)
	pack, err := check.DecodePack([]byte(tooMany))
	require.EqualError(t, err, "line 13: checks[0].params.*.default: oversized: more than 256 members")
	require.Empty(t, pack.Checks)

	// A mapping counts a key and its value as two members.
	var members strings.Builder
	for i := range check.MaxPackChildren/2 + 1 {
		fmt.Fprintf(&members, "k%d: 0, ", i)
	}
	mapping := strings.Replace(basePack, "default: failed", "default: {"+members.String()+"}", 1)
	_, err = check.DecodePack([]byte(mapping))
	require.EqualError(t, err, "line 13: checks[0].params.*.default: oversized: more than 256 members")
}

// The limits a host reads are the ones the decoder enforces.
func TestThePackLimitsAreTheHostsLimits(t *testing.T) {
	require.Equal(t, 256<<10, check.MaxPackBytes)
	require.Equal(t, 128, check.MaxChecksPerPack)
	require.Equal(t, 32, check.MaxPackDepth)
	require.Equal(t, 256, check.MaxPackChildren)
}

// A refusal names a line and a field of the format, and never a name or a value that the file chose. A name that a
// plugin chose, a binding or a param or an evidence, shows as *.
func TestARefusalQuotesNothingThatTheFileChose(t *testing.T) {
	texts := []string{
		strings.Replace(strings.Replace(basePack, "state:", sentinel+":", 1), "type: string", "type: "+sentinel, 1),
		strings.Replace(basePack, "type: string", "type: "+sentinel, 1),
		strings.Replace(basePack, "default: failed", "default: failed\n        "+sentinel+": 1", 1),
		strings.Replace(basePack, "severity: warning", "severity: "+sentinel+"\n    "+sentinel+": 1", 1),
		withBindings("    bind:\n      " + sentinel + ": {}\n"),
		withBindings("    bind:\n      " + sentinel + ": {metric: {signal: a, aggregate: [" + sentinel + "]}}\n"),
		withBindings("    evidence:\n      " + sentinel + ": [" + sentinel + "]\n"),
		withBindings("    needs: " + sentinel + "\n"),
		withBindings("    tests: {fires: " + sentinel + "}\n"),
		strings.Replace(basePack, "checks:", sentinel+"checks:", 1),
		"schema: [" + sentinel + "\n",
		"\t" + sentinel + "\n",
		"checks:\n  - " + sentinel + "\n",
		"a: &" + sentinel + " b\nc: *" + sentinel + "\n",
	}
	for i, text := range texts {
		_, err := check.DecodePack([]byte(text))
		require.Error(t, err, i)
		require.NotContains(t, err.Error(), sentinel, i)
		require.NotContains(t, err.Error(), "yaml:", i)
	}
}
