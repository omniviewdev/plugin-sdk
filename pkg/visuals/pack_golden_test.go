package visuals_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

// goldenFile is a file of a bundle: text, padded with spaces up to size bytes, or a folder.
type goldenFile struct {
	Text string `json:"text"`
	Size int    `json:"size"`
	Dir  bool   `json:"dir"`
}

func (f goldenFile) data() []byte {
	return []byte(f.Text + strings.Repeat(" ", max(0, f.Size-len(f.Text))))
}

// packGoldenCase is one line of testdata/pack.golden: a pack read by ParsePack (Parse), or a manifest's declarations
// checked whole, and what the host did with it before the code moved here. It is never regenerated from this package.
type packGoldenCase struct {
	Name         string                `json:"name"`
	Plugin       string                `json:"plugin"`
	Files        map[string]goldenFile `json:"files"`
	Parse        string                `json:"parse"`
	Capabilities []string              `json:"capabilities"`
	Visuals      bool                  `json:"visuals"` // the manifest has a visuals key
	Packs        []string              `json:"packs"`
	Message      string                `json:"message"` // empty when accepted
	Result       string                `json:"result"`  // the pack, or the report, encoded
}

func (c *packGoldenCase) bundle() fstest.MapFS {
	bundle := fstest.MapFS{}
	for name, file := range c.Files {
		if file.Dir {
			bundle[name] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
			continue
		}
		bundle[name] = &fstest.MapFile{Data: file.data()}
	}
	return bundle
}

func (c *packGoldenCase) read(name string, limit int) ([]byte, error) {
	file, ok := c.Files[name]
	if !ok {
		return nil, fmt.Errorf("%s does not exist", name)
	}
	data := file.data()
	if len(data) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return data, nil
}

func (c *packGoldenCase) manifest() config.PluginMeta {
	meta := config.PluginMeta{ID: c.Plugin, Capabilities: c.Capabilities}
	if c.Visuals {
		meta.Visuals = &config.VisualsSpec{Packs: c.Packs}
	}
	return meta
}

func packCases(t *testing.T) []packGoldenCase {
	t.Helper()
	file, err := os.Open("testdata/pack.golden")
	require.NoError(t, err)
	defer file.Close()

	var cases []packGoldenCase
	decoder := json.NewDecoder(file)
	for {
		var c packGoldenCase
		if err = decoder.Decode(&c); errors.Is(err, io.EOF) {
			require.NotEmpty(t, cases)
			return cases
		}
		require.NoError(t, err)
		cases = append(cases, c)
	}
}

func TestPacksAreAcceptedAndRefusedAsTheHostDid(t *testing.T) {
	for _, c := range packCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			var result any
			var got error
			if c.Parse != "" {
				var pack visuals.Pack
				pack, got = visuals.ParsePack(c.Plugin, c.bundle(), c.Parse)
				if got == nil {
					result = pack
				} else {
					require.Equal(t, visuals.Pack{}, pack)
				}
			} else {
				result, got = visuals.ValidateDeclared(c.manifest(), c.read)
			}
			if c.Message != "" {
				require.EqualError(t, got, c.Message)
			} else {
				require.NoError(t, got)
			}
			if c.Result != "" {
				data, err := json.Marshal(result)
				require.NoError(t, err)
				require.JSONEq(t, c.Result, string(data))
			}
		})
	}
}
