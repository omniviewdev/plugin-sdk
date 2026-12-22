package visuals

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func listOf(n int, item string) string {
	return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
}

// A list beyond its bound is kept only one entry past it, which is what the counts need to refuse it.
func TestAPacksListsAreNotDecodedPastTheirBounds(t *testing.T) {
	condition := `{"field":"name","op":"in","values":` + listOf(1000, "1") + `}`
	connection := `{"when":` + listOf(100, condition) + `}`
	doc, err := decodeDocument([]byte(`{"assets":` + listOf(5000, `{}`) + `,"types":` + listOf(10_000, `{}`) +
		`,"connections":[` + connection + `,` + strings.TrimPrefix(listOf(1000, `{}`), "[") +
		`,"rules":` + listOf(20_000, `{}`) + `}`))
	require.NoError(t, err)
	require.Len(t, doc.Assets, maxPackAssets+1)
	require.Len(t, doc.Types, maxPackTypes+1)
	require.Len(t, doc.Connections, maxPackConnections+1)
	require.Len(t, doc.Connections[0].When, maxDecodedElements)
	require.Len(t, doc.Connections[0].When[0].Values, maxDecodedElements)
	require.Len(t, doc.Rules, maxPackRules+1)
}

// longestString is the longest string token of a well-formed text.
func longestString(text []byte) int {
	longest := 0
	for i := 0; i < len(text); i++ {
		if text[i] != '"' {
			continue
		}
		end := stringEnd(text, i)
		longest = max(longest, end-i-1)
		i = end
	}
	return longest
}

// No string of a pack is decoded past what a refusal needs of it: not in the text that is decoded, and not in the
// documents that check what is left out of a list.
func TestAPacksStringsAreNotDecodedWhole(t *testing.T) {
	long := `"` + strings.Repeat("a", 100_000) + `"`
	entry := `{"id":` + long + `,"file":` + long + `,"style":{"asset":` + long + `,"identity":` + long + `},` +
		`"target":{"provider":` + long + `,"type":` + long + `,"plugin":` + long + `},` +
		`"when":[{"field":` + long + `,"key":` + long + `,"op":` + long + `}]}`
	late := func(n int) string { return "[" + strings.Repeat(`{},`, n) + entry + "]" }
	for name, text := range map[string]string{
		"the header":             `{"schema":` + long + `,"id":` + long + `}`,
		"a member name":          `{` + long + `:1}`,
		"provenance":             `{"provenance":{` + long + `:[` + long + `]}}`,
		"an asset":               `{"assets":[` + entry + `]}`,
		"a late asset":           `{"assets":` + late(2000) + `}`,
		"a late type":            `{"types":` + late(5000) + `}`,
		"a late connection":      `{"connections":` + late(300) + `}`,
		"a late condition":       `{"connections":[{"when":` + late(40) + `}]}`,
		"a late value":           `{"connections":[{"when":[{"values":[` + strings.Repeat(`1,`, 40) + long + `]}]}]}`,
		"a rule":                 `{"rules":[` + entry + `]}`,
		"a list of lists":        `{"types":[[` + long + `]]}`,
		"a text, not an object":  long,
		"an array, not a pack":   `[` + long + `]`,
		"text after the value":   `{} ` + long,
		"a graph after a header": `{"schema":` + long + `,"graph":{},"id":` + long + `}`,
	} {
		decoded := 0
		bounded, _ := boundPack([]byte(text), func(document []byte) error {
			decoded = max(decoded, longestString(document))
			return nil
		})
		require.LessOrEqual(t, longestString(bounded), maxDecodedString+1, name)
		require.LessOrEqual(t, decoded, maxDecodedString+1, "%s, left out", name)
	}
}

// The graph section measures what it holds against the style budget and names it, so its strings reach it whole.
func TestAPacksGraphIsDecodedAsItIsWritten(t *testing.T) {
	graph := `{"types":[{"target":{"provider":"a","type":"` + strings.Repeat("a", 1000) + `"},"tier":1}]}`
	bounded, err := boundPack([]byte(`{"Graph":`+graph+`,"id":"`+strings.Repeat("a", 1000)+`"}`),
		decodesAs[Document])
	require.NoError(t, err)
	require.Contains(t, string(bounded), graph)
	require.Less(t, len(bounded), len(graph)+600)
}

// A list of conditions within its own bound still has its values cut.
func TestAConnectionsValuesAreCutOnTheirOwn(t *testing.T) {
	doc, err := decodeDocument([]byte(`{"connections":[{"when":[{"values":` + listOf(1000, "1") + `}]}]}`))
	require.NoError(t, err)
	require.Len(t, doc.Connections[0].When[0].Values, maxDecodedElements)
}

// The bounds of a pack limit what is held of it and never change what is accepted.
func FuzzParsePack(f *testing.F) {
	file, err := os.Open("testdata/pack.golden")
	require.NoError(f, err)
	defer file.Close()
	decoder := json.NewDecoder(file)
	for {
		var c struct {
			Files map[string]struct {
				Text string `json:"text"`
			} `json:"files"`
		}
		if err = decoder.Decode(&c); errors.Is(err, io.EOF) {
			break
		}
		require.NoError(f, err)
		for name, member := range c.Files {
			// The longest seeds are the list bounds; a shorter list of each shape is enough to mutate.
			if strings.HasSuffix(name, ".json") && len(member.Text) < 4096 {
				f.Add([]byte(member.Text))
			}
		}
	}
	f.Add([]byte(`{"types":` + listOf(5000, `{}`) + `,"connections":[{"when":` + listOf(40, `{}`) + `}]} x`))
	f.Add([]byte("][{\"types\":[\"\xff"))
	art := fstest.MapFS{"visuals/a.svg": {Data: []byte("<svg/>")}}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > maxPackBytes {
			t.Skip()
		}
		bundle := fstest.MapFS{"visuals/a.svg": art["visuals/a.svg"], "visuals/pack.json": {Data: data}}
		pack, got := ParsePack("fixture", bundle, "visuals/pack.json")

		var whole Document
		var want Pack
		reference := strictDecode(data, &whole)
		if reference == nil {
			want, reference = whole.parse("fixture", "visuals", func(name string, limit int) ([]byte, error) {
				return readBounded(bundle, name, limit)
			}, false)
		}
		require.Equal(t, reference == nil, got == nil, "bounded: %v, whole: %v", got, reference)
		if got == nil {
			require.Equal(t, want, pack)
		} else {
			require.Equal(t, Pack{}, pack)
			require.Less(t, len(got.Error()), 2048) // no message grows with the text it refuses
		}
	})
}
