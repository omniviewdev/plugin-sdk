package pack_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// An archive is downloaded by anyone, and a source map holds the source it was built from.
func TestPackRefusesSourceMaps(t *testing.T) {
	for name, tc := range map[string]struct{ file, content string }{
		"a map file":    {"assets/entry.js.map", `{"version":3}`},
		"an inline map": {"assets/entry.js", "x()\n//# sourceMappingURL=data:application/json;base64,e30=\n"},
		"a stylesheet":  {"assets/style.css", "a{}\n/*# sourceMappingURL=data:application/json;base64,e30= */\n"},
		// A minifier writes one line and leaves the map at its end.
		"at the end of a long line": {
			"assets/entry.js",
			strings.Repeat("x();", 5<<20) + "//# sourceMappingURL=data:application/json;base64,e30=",
		},
		"at the end of a stylesheet's line": {"assets/style.css", "a{}/*# sourceMappingURL=data:,%7B%7D */"},
		"after two spaces and a tab":        {"assets/entry.js", "x() //#  \tsourceMappingURL=data:;base64,e30="},
		"an upper-case scheme":              {"assets/entry.js", "x() //# sourceMappingURL=DATA:;base64,e30="},
		"after a bare carriage return":      {"assets/entry.js", "x()\r//# sourceMappingURL=data:;base64,e30="},
		"an upper-case map":                 {"assets/entry.js.MAP", `{"version":3}`},
		"an upper-case script":              {"assets/entry.JS", "x()//# sourceMappingURL=data:;base64,e30="},
	} {
		t.Run(name, func(t *testing.T) {
			src := source(t, "ui-only")
			put(t, src.UIDir, tc.file, tc.content)
			src.UIFiles = uiFiles(t, src.UIDir, "assets/views.js", tc.file)
			_, err := pack.Collect(src)
			require.ErrorContains(t, err, tc.file)
			require.ErrorContains(t, err, "--source-maps")

			src.SourceMaps = true
			_, err = pack.Collect(src)
			require.NoError(t, err)
		})
	}
}

func TestPackKeepsWhatOnlyNamesASourceMap(t *testing.T) {
	src := source(t, "ui-only")
	put(t, src.UIDir, "assets/entry.js",
		"const mark = '//# sourceMappingURL=data:'\n//# sourceMappingURL=entry.js.map\n")
	src.UIFiles = uiFiles(t, src.UIDir, "assets/views.js", "assets/entry.js")
	_, err := pack.Collect(src)
	require.NoError(t, err)
}
