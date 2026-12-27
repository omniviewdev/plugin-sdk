package pack

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The cases of the host's rule of an SVG icon (omniview, backend/pkg/plugin, TestSVGDocument): pack takes what a
// host serves.
func TestSVGDocumentIsTheHostsRule(t *testing.T) {
	for _, document := range []string{
		"\xEF\xBB\xBF  \n<svg/>",
		`<svg width="1"></svg>`,
		"<svg\n>",
		`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg/>`,
		"<!-- one --><!-- two --><?xml-stylesheet href='x'?><svg/>",
		`<!DOCTYPE svg SYSTEM "a>b[1].dtd"><svg/>`,
	} {
		require.True(t, svgDocument([]byte(document)), document)
	}
	for _, document := range []string{
		"", "<svg", "<html><svg/></html>", "<svgfoo/>", "<svg2/>", "not a picture", "<!-- unterminated <svg/>",
		"<?xml unterminated <svg/>", `<!DOCTYPE svg [<!ENTITY a "aaaa">]><svg/>`, "<!DOCTYPE svg", "<div><svg/></div>",
		// A `>` in a quoted literal does not close the doctype: the subset after it is still one, and the `<svg` in the
		// literal is not the document.
		`<!DOCTYPE svg SYSTEM "><svg " [<!ENTITY a "aaaa">]><svg/>`,
		`<!DOCTYPE svg SYSTEM '><svg ' [<!ENTITY a "aaaa">]><svg/>`,
		`<!DOCTYPE svg SYSTEM "><svg/>`,
	} {
		require.False(t, svgDocument([]byte(document)), document)
	}
}
