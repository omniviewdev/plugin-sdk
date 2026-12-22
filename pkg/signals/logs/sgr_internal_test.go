package logs

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The colour sequences that a body keeps are the ones of a list of parameters. A sequence that has any other parameter
// is not kept: it is text, replaced like every other escape.

func sgr(params ...string) string { return "\x1b[" + strings.Join(params, ";") + "m" }

func TestEveryColourOfTheListIsKept(t *testing.T) {
	var allowed []string
	for _, p := range []int{0, 1, 2, 3, 4, 22, 23, 24, 39, 49} {
		allowed = append(allowed, strconv.Itoa(p))
	}
	for _, r := range [][2]int{{30, 37}, {40, 47}, {90, 97}, {100, 107}} {
		for p := r[0]; p <= r[1]; p++ {
			allowed = append(allowed, strconv.Itoa(p))
		}
	}
	for _, p := range allowed {
		in := "a" + sgr(p) + "b"
		out, repaired := appendBody(nil, []byte(in))
		require.False(t, repaired, "parameter %s", p)
		require.Equal(t, in, string(out), "parameter %s", p)
	}
	for _, in := range []string{
		"\x1b[m", sgr("1", "31"), sgr("1", "4", "93", "104"), sgr("0", "1", "3", "4", "22", "23", "24", "39", "49"),
		sgr("38", "5", "0"), sgr("38", "5", "255"), sgr("48", "5", "196"),
		sgr("38", "2", "0", "128", "255"), sgr("48", "2", "255", "255", "255"), sgr("1", "38", "5", "1", "4"),
		sgr("38", "2", "1", "2", "3", "48", "5", "7"),
	} {
		out, repaired := appendBody(nil, []byte(in+"x"))
		require.False(t, repaired, "%q", in)
		require.Equal(t, in+"x", string(out))
	}
}

func TestEveryColourThatIsNotOfTheListIsReplaced(t *testing.T) {
	var refused []string
	for _, p := range []int{
		5, 6, 7, 8, 9, 25, 26, 27, 28, 29, 38, 48, 50, 51, 52, 53, 58, 59, 60, 73, 98, 99, 108, 109, 255,
	} {
		refused = append(refused, strconv.Itoa(p))
	}
	for p := 10; p <= 20; p++ {
		refused = append(refused, strconv.Itoa(p))
	}
	for _, p := range refused {
		in := "a" + sgr(p) + "b"
		out, repaired := appendBody(nil, []byte(in))
		require.True(t, repaired, "parameter %s", p)
		require.Equal(t, "a"+fffd+"["+p+"mb", string(out), "parameter %s", p)
	}
	for _, in := range []string{
		sgr("1", "8"), sgr("8", "1"), sgr("0", "7", "1"), // one parameter that is not in the list refuses the sequence
		sgr("38"), sgr("38", "5"), sgr("38", "5", "256"), sgr("38", "5", "1000"), sgr("38", "6", "1"), sgr("48", "1", "2"),
		sgr("38", "2", "1", "2"), sgr("38", "2", "1", "2", "256"), sgr("38", "2", "256", "0", "0"), sgr("48", "2"),
		"\x1b[38:5:1m", "\x1b[1:2m", "\x1b[38:2::1:2:3m", // a colon is not read
		"\x1b[?25m", "\x1b[>1m", "\x1b[1 m", "\x1b[1$m", "\x1b[-1m", "\x1b[+1m", "\x1b[1.5m", "\x1b[1,2m",
		"\x1b[0001m", "\x1b[1000m", // a parameter is at most three digits
		"\x1b[" + strings.Repeat(";", 16) + "m",   // seventeen parameters, all empty
		"\x1b[" + strings.Repeat("1;", 15) + "1m", // sixteen parameters is allowed, but 34 bytes is not
	} {
		out, repaired := appendBody(nil, []byte(in+"x"))
		require.True(t, repaired, "%q", in)
		require.NotContains(t, string(out), "\x1b", "%q", in)
	}
}

func TestAnEmptyParameterIsAResetAndTheCountIsHeld(t *testing.T) {
	for _, tc := range []struct {
		in   string
		kept bool
	}{
		{"\x1b[;m", true},
		{"\x1b[1;;3m", true},
		{"\x1b[" + strings.Repeat(";", 15) + "m", true},  // sixteen parameters
		{"\x1b[" + strings.Repeat(";", 16) + "m", false}, // seventeen
	} {
		out, repaired := appendBody(nil, []byte(tc.in))
		require.Equal(t, !tc.kept, repaired, "%q", tc.in)
		if tc.kept {
			require.Equal(t, tc.in, string(out))
		}
	}
}

// A repaired sequence is text from then on: what follows its escape is visible and inert.
func TestARefusedColourLeavesItsTextVisible(t *testing.T) {
	out, repaired := appendBody(nil, []byte("\x1b[8msecret\x1b[0m"))
	require.True(t, repaired)
	require.Equal(t, fffd+"[8msecret\x1b[0m", string(out))
}
