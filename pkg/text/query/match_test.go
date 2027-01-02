package query_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/query"
	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// compiled reads a search that is known to be good.
func compiled(t testing.TB, text string, options query.Options) *query.Matcher {
	t.Helper()
	q, err := query.Parse(text)
	require.NoError(t, err)
	m, err := query.Compile(q.Root, options)
	require.NoError(t, err)
	return m
}

// matches scans the line and tests it, and holds that MayMatch does not rule out a line that matches.
func matches(t testing.TB, text, line string, options query.Options) bool {
	t.Helper()
	m, keys, r := compiled(t, text, options), scan.NewKeys(), new(scan.Record)
	scan.NewScanner(keys).Scan([]byte(line), r)
	got := m.Match([]byte(line), r, keys)
	require.True(t, !got || m.MayMatch([]byte(line)), "MayMatch rules out a line that matches %s: %s", text, line)
	return got
}

func TestMatch(t *testing.T) {
	const (
		order = `{"level":"error","msg":"Payment timed out","http":{"status":502,"path":"/api/v1/pay"},` +
			`"took":"1.2s","size":2048,"user":"Ann \"A\" Lee"}`
		logfmt = `level=warn msg="retrying payment 481220 in 200ms" took=250ms user=ann tag=a tag=b empty=`
		colors = "\x1b[31mERR\x1b[0m pay\x1b[1mment\x1b[0m failed port=\x1b[36m8080\x1b[0m"
		pino   = `{"level":30,"msg":"ready"}`
	)
	for _, tc := range []struct {
		search, line string
		want         bool
	}{
		{"", order, true},
		{"TIMED", order, true},
		{`"payment timed out"`, order, true},
		{`"timed payment"`, order, false},
		{"payment refused", order, false},
		{"payment OR refused", order, true},
		{"-refused", order, true},
		{"-payment", order, false},
		{"NOT (refused OR denied)", order, true},
		{"payment -refused status", order, true},

		{"http.status:502", order, true},
		{"http.status:50", order, false},
		{"status:502", order, false},
		{"-status:502", order, true},
		{"http.status:(500 OR 502)", order, true},
		{"http.status:>=500", order, true},
		{"http.status:<500", order, false},
		{"http.status:*", order, true},
		{"status:*", order, false},
		{"http.path:/api/*", order, true},
		{"http.path:*pay", order, true},
		{"http.path:/api/*/pay", order, true},
		{"http.path:/api*api/v1/pay", order, false},
		{"http.path:*V1*", order, false},
		{"took:>200ms", order, true},
		{"took:>=1200ms", order, true},
		{"took:>2s", order, false},
		{"took:>1", order, false}, // no unit, so nobody knows how long that is
		{"size:>1KiB", order, true},
		{"size:<=2KiB", order, true},
		{"size:>1s", order, false},
		{"msg:>1", order, false},
		{`user:"Ann \"A\" Lee"`, order, true},

		{"level:error", order, true},
		{"level:ERR", order, true},
		{"level:>=warn", order, true},
		{"level:>error", order, false},
		{"level:<=warning", logfmt, true},
		{"level:*", logfmt, true},
		{"level:>=trace", pino, false},
		{"level:30", pino, true},
		{"level:>=30", pino, true},
		{"level:*", pino, true},
		{"level:*", "no level here", false},
		{"-level:error", "no level here", true},
		{"level=warn", logfmt, true},

		{"tag:b", logfmt, true},
		{"-tag:a", logfmt, false},
		{`empty:""`, logfmt, true},
		{"empty:*", logfmt, true},
		{`msg="retrying`, logfmt, true},

		{`/payment \d+ in/`, logfmt, true},
		{`/PAYMENT \d+/`, logfmt, true},
		{`/payment \d+$/`, logfmt, false},

		{`pattern:"retrying payment <_> in <_>"`, logfmt, true},
		{`pattern:"retrying payment <_>"`, logfmt, true},
		{`pattern:"payment <_>"`, logfmt, false},
		{`pattern:"<_> in 200ms"`, logfmt, true},
		{`pattern:"retrying payment"`, logfmt, false},

		{`"err payment failed"`, colors, true},
		{"port:8080", colors, true},
		{"[31m", colors, false},
		{"level:error", colors, true},
	} {
		t.Run(tc.search, func(t *testing.T) {
			search := tc.search
			if search == `msg="retrying` {
				search = `"msg=\"retrying"`
			}
			require.Equal(t, tc.want, matches(t, search, tc.line, query.Options{}), "%s on %q", tc.search, tc.line)
		})
	}
}

func TestOptions(t *testing.T) {
	either := query.Options{MatchCase: false, WholeWords: false}
	exact := query.Options{MatchCase: true, WholeWords: false}
	whole := query.Options{MatchCase: false, WholeWords: true}
	both := query.Options{MatchCase: true, WholeWords: true}
	for _, tc := range []struct {
		search, line string
		options      query.Options
		want         bool
	}{
		{"Time", "a timeout", either, true},
		{"Time", "a timeout", exact, false},
		{"time", "a timeout", exact, true},
		{"time", "a timeout", whole, false},
		{"Time", "overtime, time", whole, true},
		{"Time", "overtime, time", both, false},
		{"time", "time_out runtime", whole, false},
		{"time", "time", whole, true},
		{`"[time]"`, "a[time]b", whole, true},
		{"TIME=", "time=5", whole, true},
		{"ÉTAT", "un état", either, true},
		{"ÉTAT", "un état", exact, false},
		{"état", "un état", exact, true},
		{"état", "l'état est", whole, true},
		{"tat", "un état", whole, false},
		{"kelvin", "273 \u212aelvin", either, true}, // the sign for kelvin
		{"kelvin", "273 \u212aelvin", exact, false},
		{"273 k", "273 \u212a", either, true},
		{"assess", "a\u017f\u017fe\u017fs", either, true}, // the long s
		{"sum", "\u017fum", either, true},
		{"sum", "\u015fum", either, false},
		{"\u212a", "3 k", either, true},
		{`/time\w*/`, "a Timeout", either, true},
		{`/time\w*/`, "a Timeout", exact, false},
		{`/time/`, "a Timeout", whole, false},
		{`/time|date/`, "the date", whole, true},
		{`/état/`, "un état", whole, true},
		{`/tat/`, "un état", whole, false},
		{`/\[time\]/`, "at [time]", whole, true},
		{`/\Qtime/`, "at time", whole, true},
		{`/\Qtime/`, "a timeout", whole, false},
		{`/(?-i:Time)/`, "at time", whole, false},
		{"user:Ann", "user=ann", either, false},
	} {
		got := matches(t, tc.search, tc.line, tc.options)
		require.Equal(t, tc.want, got, "%s on %q with %+v", tc.search, tc.line, tc.options)
	}
}

// A text whose start comes back inside it must not hide a match that begins there.
func TestATextThatRepeatsItselfIsFound(t *testing.T) {
	ones := strings.Repeat("1", 50)
	for _, text := range []string{"aab", "abab", "abacabad", "aaaa", "sks", ones + "2", ones + "k", "k" + ones} {
		for _, before := range []string{"", "a", "aa", "ab", "aba", "abacaba", "sk", "\u017fk", ones + ones + ones} {
			require.True(t, matches(t, text, before+strings.ToUpper(text), query.Options{}), "%s after %s", text, before)
			cut := before + text[:len(text)-1]
			want := strings.Contains(strings.ReplaceAll(cut, "\u017f", "s"), text)
			require.Equal(t, want, matches(t, text, cut, query.Options{}), "%s in %s", text, cut)
		}
	}
}

func TestMayMatchLooksAtTheTextAlone(t *testing.T) {
	line := []byte(`{"status":502,"msg":"timed out"}`)
	for search, want := range map[string]bool{
		"":                          true,
		"timed":                     true,
		"refused":                   false,
		"status:200":                true, // it takes a scan to know
		"refused status:502":        false,
		"refused OR status:200":     true,
		"-timed":                    false,
		"-(timed status:200)":       true,
		"-(refused status:502)":     true,
		"/refus/ level:error":       false,
		`-pattern:"<_>" -"timed o"`: false,
	} {
		require.Equal(t, want, compiled(t, search, query.Options{}).MayMatch(line), search)
	}
}

func TestATreeMadeByHandIsChecked(t *testing.T) {
	for _, root := range []query.Node{
		query.Regex("("),
		query.Not{Node: query.Field{Name: "a", Op: query.Less, Value: "x", Glob: false}},
		query.And{query.Text("a"), query.Or{query.Regex("[")}},
	} {
		_, err := query.Compile(root, query.Options{})
		require.Error(t, err)
	}
}

func TestMatchAllocatesNothing(t *testing.T) {
	line := []byte(`{"level":"error","msg":"Payment timed out","status":502,"took":"1.25s","path":"/api/v1/pay"}`)
	keys, r := scan.NewKeys(), new(scan.Record)
	scan.NewScanner(keys).Scan(line, r)
	for _, search := range []string{
		"timed", `-"refused now"`, "level:>=warn", "status:(500 OR 502)", "took:>200ms", "path:/api/*",
		`pattern:"Payment <_>"`,
	} {
		m := compiled(t, search, query.Options{})
		require.Zero(t, testing.AllocsPerRun(100, func() {
			if !m.MayMatch(line) || !m.Match(line, r, keys) {
				t.Error(search)
			}
		}), search)
	}
}

// BenchmarkMatch measures one search on one line of 240 bytes, which the last word of the message decides.
func BenchmarkMatch(b *testing.B) {
	line := []byte(`{"level":"error","ts":"2027-01-01T17:19:02.113Z","logger":"http",` +
		`"msg":"payment authorization failed","http":{"method":"POST","path":"/api/v1/checkout","status":502},` +
		`"duration_ms":812.4,"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`)
	keys, r := scan.NewKeys(), new(scan.Record)
	s := scan.NewScanner(keys)
	s.Scan(line, r)
	for name, search := range map[string]string{
		"text": "refused", "phrase": `"authorization refused"`, "regex": `/order-\d+ failed/`,
		"level": "level:>=warn", "number": "http.status:>=500", "value": "http.path:/api/v1/checkout",
		"all": `http.status:>=500 http.path:/api/* -healthz "authorization failed"`,
	} {
		m := compiled(b, search, query.Options{})
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				m.Match(line, r, keys)
			}
		})
	}
	b.Run("repeats", func(b *testing.B) {
		m, long := compiled(b, strings.Repeat("1", 2_000)+"2", query.Options{}), []byte(strings.Repeat("1", scan.MaxLine))
		b.ReportAllocs()
		for b.Loop() {
			m.MayMatch(long)
		}
	})
	// Most lines do not match, and this is what it saves not to read them.
	rare := compiled(b, "refused http.status:>=500", query.Options{})
	b.Run("text-before-scan", func(b *testing.B) {
		for b.Loop() {
			if rare.MayMatch(line) {
				s.Scan(line, r)
			}
		}
	})
	b.Run("scan-before-text", func(b *testing.B) {
		for b.Loop() {
			s.Scan(line, r)
			rare.Match(line, r, keys)
		}
	})
}
