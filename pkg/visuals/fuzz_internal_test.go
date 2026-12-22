package visuals

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// addRules seeds f with every rule of the golden corpus.
func addRules(f *testing.F) {
	f.Helper()
	file, err := os.Open("testdata/refusals.golden")
	require.NoError(f, err)
	defer file.Close()
	decoder := json.NewDecoder(file)
	for {
		var c struct {
			Rule string `json:"rule"`
		}
		if err = decoder.Decode(&c); errors.Is(err, io.EOF) {
			return
		}
		require.NoError(f, err)
		f.Add([]byte(c.Rule))
	}
}

// decodeWhole is the decoder without its bounds: everything is read, then validated, as the host did.
func decodeWhole(raw []byte, context RuleContext) (Rule, error) {
	var rule Rule
	if err := strictDecode(raw, &rule); err != nil {
		return rule, err
	}
	return rule, validateRule(&rule, context)
}

// mostKept is the longest string a decoder here holds. A byte that is not UTF-8
// decodes to the three bytes of U+FFFD, so text short enough to be read whole
// can still grow to three times its length.
const mostKept = 3 * (maxDecodedString + utf8.UTFMax)

// The bounds of DecodeRule limit what it holds and never change what is accepted.
func FuzzDecodeRule(f *testing.F) {
	addRules(f)
	long := `{"id":"a","when":"` + strings.Repeat("a", 600)
	for _, seed := range []string{"", "][", "]]]][[[[", `{"when":[[[[[[`, long} {
		f.Add([]byte(seed))
	}
	contexts := []RuleContext{{User: true}, {Assets: map[string]Mode{"logo": ModeImage}}}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > MaxRuleBytes {
			t.Skip()
		}
		decoded, decodeErr := DecodeRule(raw)
		require.LessOrEqual(t, len(decoded.When), maxDecodedElements)
		for _, selector := range decoded.When {
			require.LessOrEqual(t, len(selector.Values), maxDecodedElements)
		}
		require.LessOrEqual(t, len(decoded.Label), mostKept)
		for _, context := range contexts {
			err := decodeErr
			if err == nil {
				err = ValidateRule(decoded, context)
			}
			want, wantErr := decodeWhole(raw, context)
			require.Equal(t, wantErr == nil, err == nil, "bounded: %v, whole: %v", err, wantErr)
			if err == nil {
				require.Equal(t, want, decoded)
			}
		}
	})
}

func FuzzScalarUnmarshalJSON(f *testing.F) {
	for _, seed := range []string{
		``, `"`, `"a"`, `1`, `-0`, `1e999`, `true`, `null`, `[]`,
		`"` + strings.Repeat(`\ud83d\ude00`, 200) + `"`, `"` + strings.Repeat("é", 600) + `\q"`,
		`"` + strings.Repeat("a", 600) + `\`,
		`"` + strings.Repeat(`\ud83d\ude00é\n\"\u0001\u2028<`, 100) + "\x81\xe2\x80" + `\ud800"`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var value Scalar
		if value.UnmarshalJSON(data) != nil {
			return
		}
		require.True(t, json.Valid(bytes.TrimSpace(data))) // the space trimmed is wider than JSON's
		require.LessOrEqual(t, len(value.Text()), mostKept)
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		if value.Kind() == ScalarString {
			// What was cut is counted to the byte.
			var whole string
			require.NoError(t, json.Unmarshal(bytes.TrimSpace(data), &whole))
			wholeEncoded, wholeErr := json.Marshal(whole)
			require.NoError(t, wholeErr)
			require.Equal(t, len(wholeEncoded), len(encoded)+value.cut)
		}
		var again Scalar
		require.NoError(t, again.UnmarshalJSON(encoded))
		value.cut = 0 // encoding holds only what was kept
		if len(value.Text()) <= maxDecodedString {
			require.Equal(t, value, again)
		} else {
			require.Equal(t, value.Kind(), again.Kind())
			require.Greater(t, len(again.Text()), maxValueBytes)
		}
	})
}

func FuzzValidateRule(f *testing.F) {
	f.Add("user/a", "label", "fixture", "apps/*", "name", "key", "in", "value", "box", "logo", "red", "container")
	f.Add("", "", "", "", "", "", "", "", "", "", "", "")
	f.Fuzz(func(t *testing.T, id, label, provider, kind, field, key, op, value, icon, asset, tone, part string) {
		scalar := StringScalar(value)
		rule := Rule{
			ID: id, Label: label, Target: Target{Provider: provider, Type: kind}, Part: part,
			When:  []Selector{{Field: field, Key: key, Op: Op(op), Value: &scalar, Values: []Scalar{scalar}}},
			Style: Style{Icon: icon, Asset: asset, Tone: Tone(tone), Identity: label},
		}
		for _, context := range []RuleContext{{User: true}, {}} {
			if err := ValidateRule(rule, context); err != nil {
				require.NotEmpty(t, err.Error())
			}
		}
	})
}

func FuzzDecodeGraphHints(f *testing.F) {
	file, err := os.Open("testdata/graph.golden")
	require.NoError(f, err)
	defer file.Close()
	decoder := json.NewDecoder(file)
	for {
		var c struct {
			Packs []string `json:"packs"`
		}
		if err = decoder.Decode(&c); errors.Is(err, io.EOF) {
			break
		}
		require.NoError(f, err)
		for _, pack := range c.Packs {
			f.Add([]byte(pack))
		}
	}
	for _, seed := range []string{"][", `{"lenses":[{"relations":[[[[[[[[`, "{\"types\":\"\xff\"}"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		hints, warnings, refused := DecodeGraphHints("pgo", data)
		if refused != nil {
			var problem *GraphHintError
			require.ErrorAs(t, refused, &problem)
			require.Less(t, len(refused.Error()), 2048) // no message grows with the text it refuses
			require.Nil(t, hints)
			require.Nil(t, warnings)
			return
		}
		require.LessOrEqual(t, len(hints.Types), maxGraphTypes)
		require.LessOrEqual(t, len(hints.Relations), maxGraphRelations)
		require.LessOrEqual(t, len(hints.Lenses), maxGraphLenses)
		require.LessOrEqual(t, len(warnings), maxGraphWarnings+1)
		var budget GraphBudget
		require.NoError(t, budget.Add(hints))
		// What is accepted and encoded again is accepted again, with nothing left to move into range.
		encoded, marshalErr := json.Marshal(hints)
		require.NoError(t, marshalErr)
		if len(encoded) > MaxGraphBytes {
			return
		}
		_, again, refusal := DecodeGraphHints("pgo", encoded)
		if refusal == nil {
			require.Empty(t, again)
		}
	})
}

func FuzzGraphLensRelationsUnmarshalJSON(f *testing.F) {
	for _, seed := range []string{
		``, `"all"`, `"`, `[]`, `["owns"]`, `[1]`, `null`, `][`, `[[[[`, `["a,b",`,
		"[" + strings.Repeat(`"owns",`, 300) + `"owns"]`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var relations GraphLensRelations
		if relations.UnmarshalJSON(data) != nil {
			require.Nil(t, relations)
			return
		}
		require.True(t, json.Valid(data))
		require.LessOrEqual(t, len(relations), maxGraphRelations)
	})
}

func FuzzValidPackID(f *testing.F) {
	for _, seed := range []string{"", "/", "a/b", "a b/c", strings.Repeat("a", 200) + "/b"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, id string) {
		if ValidPackID(id) {
			require.LessOrEqual(t, len(id), maxPackIDBytes)
			require.Contains(t, id, "/")
		}
	})
}
