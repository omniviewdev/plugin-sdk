package wordlist_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/wordlist"
)

func list(n int, item string) []byte {
	var b strings.Builder
	b.WriteByte('[')
	for i := range n {
		if i != 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(item))
	}
	b.WriteByte(']')
	return []byte(b.String())
}

func TestCheckJSONAdmitsAListInsideTheLimits(t *testing.T) {
	require.NoError(t, wordlist.CheckJSON([]byte(`[]`), 8, 32))
	require.NoError(t, wordlist.CheckJSON([]byte(` [ "a" , "b" ] `), 8, 32))
	require.NoError(t, wordlist.CheckJSON(list(8, "a"), 8, 32))
	require.NoError(t, wordlist.CheckJSON(list(1, strings.Repeat("a", 32)), 8, 32))
}

func TestCheckJSONRefusesWhatTheTypedDecodeWouldHaveToBuild(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  []byte
		want error
	}{
		"nine items":            {list(9, "a"), wordlist.ErrItems},
		"a million items":       {list(1<<20, "a"), wordlist.ErrItems},
		"a long item":           {list(1, strings.Repeat("a", 33)), wordlist.ErrItemBytes},
		"a very long item":      {list(1, strings.Repeat("a", 1<<20)), wordlist.ErrItemBytes},
		"a number":              {[]byte(`[1]`), wordlist.ErrShape},
		"a null":                {[]byte(`["a",null]`), wordlist.ErrShape},
		"a nested list":         {[]byte(`[["a"]]`), wordlist.ErrShape},
		"an object":             {[]byte(`[{"a":1}]`), wordlist.ErrShape},
		"a string, not a list":  {[]byte(`"a"`), wordlist.ErrShape},
		"an object, not a list": {[]byte(`{"a":"b"}`), wordlist.ErrShape},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, wordlist.CheckJSON(tc.raw, 8, 32), tc.want)
		})
	}
}

// The check reads no further than the first item that breaks a limit, so what it allocates does not grow with a list
// that is as long as the message allows.
func TestCheckJSONStopsAtTheFirstItemOverTheLimit(t *testing.T) {
	nine, huge := list(9, "a"), list(1<<20, "a")
	short := testing.AllocsPerRun(20, func() { _ = wordlist.CheckJSON(nine, 8, 32) })
	long := testing.AllocsPerRun(20, func() { _ = wordlist.CheckJSON(huge, 8, 32) })
	require.LessOrEqual(t, long, short+1)
}
