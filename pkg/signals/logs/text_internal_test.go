package logs

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// The body rule. A log body is untrusted text that a person reads in a window and that an agent may read, so it is held
// to one rule where the reader copies it:
//
//   - It is UTF-8: each byte that is not part of a character becomes U+FFFD, one for each byte, as the window's encoder
//     replaces it.
//   - A tab is kept. An escape sequence of colour (ESC [ and digits, semicolons and colons, then m) is kept as data:
//     the
//     window's log view renders it as colour, and nothing else does anything with it.
//   - Every other control character (C0, DEL and C1), every other ESC, every format character (Unicode category Cf) and
//     the line and paragraph separators become U+FFFD.
//   - A body that the rule changed is flagged, and its frame says CauseUTF8.

const fffd = "\uFFFD"

// colour is the shape of a colour sequence, which the parameters of it are checked against in pkg/signals.
var colourShape = regexp.MustCompile(`^\x1b\[[0-9;]{0,29}m`)

func TestTheBodyRule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in       string
		want     string
		repaired bool
	}{
		{"plain text", "GET /api 200 ok", "GET /api 200 ok", false},
		{"an empty body", "", "", false},
		{"text of many scripts", "héllo 日本語 Привет 🙂", "héllo 日本語 Привет 🙂", false},
		{"a tab is kept", "a\tb", "a\tb", false},
		{"a colour is kept", "\x1b[31mred\x1b[0m done", "\x1b[31mred\x1b[0m done", false},
		{"a reset without parameters is kept", "\x1b[mx", "\x1b[mx", false},
		{"a 256 colour is kept", "\x1b[1;38;5;196mx", "\x1b[1;38;5;196mx", false},
		{"a true colour with semicolons is kept", "\x1b[38;2;1;2;3mx", "\x1b[38;2;1;2;3mx", false},
		{"a colour with colons is not kept", "\x1b[38:2::1:2:3mx", fffd + "[38:2::1:2:3mx", true},
		{"a title is not kept", "\x1b]0;title\x07x", fffd + "]0;title" + fffd + "x", true},
		{"a link is not kept", "\x1b]8;;http://e\x1b\\t", fffd + "]8;;http://e" + fffd + "\\t", true},
		{"a cursor move is not kept", "a\x1b[2Kb", "a" + fffd + "[2Kb", true},
		{"a colour that does not end is not kept", "\x1b[31", fffd + "[31", true},
		{"an escape at the end is not kept", "x\x1b", "x" + fffd, true},
		{"a colour that is too long is not kept", "\x1b[" + strings.Repeat("1;", 20) + "mx",
			fffd + "[" + strings.Repeat("1;", 20) + "mx", true},
		{"a colour of the longest length is kept", "\x1b[" + strings.Repeat("1;", 14) + "1mx",
			"\x1b[" + strings.Repeat("1;", 14) + "1mx", false},
		{"NUL", "a\x00b", "a" + fffd + "b", true},
		{"BEL", "a\x07b", "a" + fffd + "b", true},
		{"a carriage return inside a line", "50%\r100%", "50%" + fffd + "100%", true},
		{"DEL", "a\x7fb", "a" + fffd + "b", true},
		{"a C1 control", "a\u0085b\u009bc", "a" + fffd + "b" + fffd + "c", true},
		{"a zero-width space", "a\u200bb", "a" + fffd + "b", true},
		{"a zero-width joiner", "a\u200db", "a" + fffd + "b", true},
		{"a right-to-left override", "a\u202eb", "a" + fffd + "b", true},
		{"a bidirectional isolate", "a\u2066b", "a" + fffd + "b", true},
		{"a byte order mark", "\ufeffa", fffd + "a", true},
		{"a soft hyphen", "a\u00adb", "a" + fffd + "b", true},
		{"a tag character", "a\U000e0041b", "a" + fffd + "b", true},
		{"a line separator", "a\u2028b", "a" + fffd + "b", true},
		{"a paragraph separator", "a\u2029b", "a" + fffd + "b", true},
		{"a lone high byte", "a\xffb", "a" + fffd + "b", true},
		{"a character cut short", "a\xe2\x82", "a" + fffd + fffd, true},
		{"an overlong form", "\xc0\xaf", fffd + fffd, true},
		{"a surrogate", "\xed\xa0\x80", fffd + fffd + fffd, true},
		{"the replacement character itself", "a" + fffd + "b", "a" + fffd + "b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, repaired := appendBody(nil, []byte(tc.in))
			require.Equal(t, tc.want, string(got))
			require.Equal(t, tc.repaired, repaired)
		})
	}
}

func TestTheBodyRuleAppendsToWhatIsThere(t *testing.T) {
	got, repaired := appendBody([]byte("head:"), []byte("a\x00b"))
	require.Equal(t, "head:a"+fffd+"b", string(got))
	require.True(t, repaired)
}

func TestTheBodyRuleAllocatesNothingWithRoom(t *testing.T) {
	dst := make([]byte, 0, 1<<10)
	for _, in := range []string{"plain text", "\x1b[31mred\x1b[0m", "a\x00\xffb\u202ec\x1b]0;x\x07", "日本語"} {
		src := []byte(in)
		require.Zero(t, testing.AllocsPerRun(10, func() { _, _ = appendBody(dst[:0], src) }), in)
	}
}

// unsafeRune is the rule's own list, written here from the Unicode tables and not from the code that it tests.
func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
}

// requireCleanBody checks what the body rule promises of a body.
func requireCleanBody[S ~string | ~[]byte](t testing.TB, text S) {
	t.Helper()
	body := []byte(text)
	require.True(t, utf8.Valid(body), "a body is UTF-8")
	for i := 0; i < len(body); {
		if body[i] == '\x1b' {
			n := len(colourShape.Find(body[i:]))
			require.Positive(t, n, "an escape is the start of a colour and nothing else")
			i += n
			continue
		}
		r, size := utf8.DecodeRune(body[i:])
		require.True(t, r == '\t' || !unsafeRune(r), "a body holds no control or format character: %U", r)
		i += size
	}
}

func FuzzBodyRule(f *testing.F) {
	for _, seed := range []string{
		"", "plain", "\x1b[31mx\x1b[0m", "\x1b]0;t\x07", "a\x00b", "\xff\xfe", "a\u202eb", "\U000e0041", "\x1b", "\x1b[",
		"\x1b[1;2;3m\x1b[", strings.Repeat("\x1b[1m", 40),
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		out, repaired := appendBody(nil, in)
		requireCleanBody(t, out)
		if !repaired {
			require.True(t, bytes.Equal(in, out), "a body that the rule did not change is the bytes of the source")
		}
		again, repairedAgain := appendBody(nil, out)
		require.Equal(t, out, again, "the rule is idempotent")
		require.False(t, repairedAgain, "and finds nothing to change in what it made")
	})
}
