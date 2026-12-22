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
