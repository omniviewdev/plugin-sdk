package scan_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// A color may stand between semicolons or colons. Between colons it may name a color space first.
func TestTheFormsOfAColor(t *testing.T) {
	rgb, palette := scan.Style{Text: scan.TrueColor | 0x010203}, scan.Style{Text: scan.PaletteColor | 208}
	bold := rgb
	bold.Bold = true
	for codes, want := range map[string][]scan.Style{
		"38;2;1;2;3":    {rgb},
		"38:2:1:2:3":    {rgb},
		"38:2::1:2:3":   {rgb},
		"38:2:0:1:2:3":  {rgb},
		"38:2::1:2:3;1": {bold},
		"38;5;208":      {palette},
		"38:5:208":      {palette},
		"48:2::1:2:3":   {{Background: rgb.Text}},
		"4:3":           nil, // a wavy line
		"58:2::1:2:3":   nil, // the color of the line under the text
	} {
		r, _ := read("\x1b[" + codes + "mERROR\x1b[0m")
		require.ElementsMatch(t, want, r.Styles, codes)
	}
}
