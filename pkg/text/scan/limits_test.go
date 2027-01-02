package scan_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// A line past a limit keeps what was read before it.
func TestALineOverALimitIsCut(t *testing.T) {
	var fields, objects strings.Builder
	for i := range scan.MaxFields + 1 {
		fmt.Fprintf(&fields, `,"k%d":1`, i)
	}
	for range scan.MaxDepth {
		objects.WriteString(`{"a":`)
	}
	closing := strings.Repeat("}", scan.MaxDepth+1)
	long := strings.Repeat("é", scan.MaxLine)
	for name, tc := range map[string]struct {
		line   string
		format scan.FormatID
	}{
		"too many fields in json":   {`{"level":"info"` + fields.String() + `}`, scan.JSON},
		"too many fields in logfmt": {"level=info" + strings.Repeat(" a=1", scan.MaxFields), scan.Logfmt},
		"objects too deep":          {`{"level":"info","x":` + objects.String() + "1" + closing, scan.JSON},
		"lists too deep":            {`{"level":"info","x":` + strings.Repeat("[", scan.MaxDepth) + "1", scan.JSON},
		"a list without end":        {`{"level":"info","x":[1` + strings.Repeat(",1", 20000) + "]}", scan.JSON},
		"a name too long":           {`{"level":"info","` + strings.Repeat("a", scan.MaxKey+1) + `":1}`, scan.JSON},
		"a path too long":           {`{"level":"info","a":{"` + strings.Repeat("a", scan.MaxKey-1) + `":1}}`, scan.JSON},
		"json too long":             {`{"level":"info","msg":"` + long + `"}`, scan.JSON},
		"logfmt too long":           {"level=info a=1 msg=" + long, scan.Logfmt},
		"color too long":            {"\x1b[32mINFO\x1b[0m " + long, scan.Plain},
		"text too long":             {"INFO " + long, scan.Plain},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := read(tc.line)
			check(t, []byte(tc.line), r)
			require.NotZero(t, r.Flags&scan.FlagCut)
			require.Equal(t, tc.format, r.Format)
			require.Equal(t, severity.Info, r.Level)
		})
	}
}

func TestALineAtTheLimitsIsWhole(t *testing.T) {
	for _, line := range []string{
		strings.Repeat("a", scan.MaxLine),
		`{"a":` + strings.Repeat("[", scan.MaxDepth-1) + strings.Repeat("]", scan.MaxDepth-1) + "}",
		`{"` + strings.Repeat("a", scan.MaxKey) + `":1}`,
		strings.Repeat(" a=1", scan.MaxFields),
	} {
		r, _ := read(line)
		require.Zero(t, r.Flags&scan.FlagCut, "%.40s", line)
	}
}

func TestNamesAreBounded(t *testing.T) {
	keys, r := scan.NewKeys(), new(scan.Record)
	s := newScanner(keys)
	for i := range scan.MaxKeys {
		s.Scan(fmt.Appendf(nil, `{"id%d":1}`, i), r)
	}
	line := []byte(`{"level":"error","id7":"old","msg":"failed","time":"2027-01-01T17:19:02Z"}`)
	s.Scan(line, r)
	require.Equal(t, scan.MaxKeys, keys.Len())
	require.Len(t, r.Fields, 1, "a name that is known is still listed")
	require.NotZero(t, r.Flags&scan.FlagCut)
	require.Equal(t, severity.Error, r.Level, "what a field says of the line is still read")
	require.Equal(t, "failed", string(r.Bytes(line, r.Message)))
	require.NotZero(t, r.Time)
}

func TestHiddenCharactersAreFlagged(t *testing.T) {
	long := strings.Repeat("a", scan.MaxLine)
	for line, want := range map[string]bool{
		"plain\ttext":                     false,
		"café, 日本語　and €":                 false,
		"👍🏽 done":                         false,
		"bell \a":                         true,
		"delete \x7f":                     true,
		"returns\rover":                   true,
		"reversed \u202etxt.exe":          true,
		"zero\u200bwidth":                 true,
		"not UTF-8 \xff":                  true,
		"line\u2028separator":             true,
		"\x1b[31mred\x1b[0m":              false,
		"\x1b[31mred\x1b[0m bell \a":      true,
		"\x1b[31m" + long + "aa\x1b[0m":   false,
		"\x1b[31m" + long + "aa\x1b[0m\a": true,
	} {
		r, _ := read(line)
		require.Equal(t, want, r.Flags&scan.FlagHidden != 0, "%q", line)
	}
}
