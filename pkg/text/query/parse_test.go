package query_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/query"
	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

func is(name, value string) query.Field {
	return query.Field{Name: name, Op: query.Equal, Value: value, Glob: false}
}

func glob(name, value string) query.Field {
	return query.Field{Name: name, Op: query.Equal, Value: value, Glob: true}
}

func compare(name string, op query.Op, value string) query.Field {
	return query.Field{Name: name, Op: op, Value: value, Glob: false}
}

type parseCase struct {
	text string
	want query.Node
	// printed is what the tree prints, and text when it is empty.
	printed string
}

func parseCases() []parseCase {
	const a, b, c = query.Text("a"), query.Text("b"), query.Text("c")
	return []parseCase{
		{"timeout", query.Text("timeout"), ""},
		{`"timed out"`, query.Text("timed out"), ""},
		{`"timeout"`, query.Text("timeout"), "timeout"},
		{`"a \"b\" \\ \c"`, query.Text(`a "b" \ \c`), `"a \"b\" \\ \\c"`},
		{`""`, query.Text(""), ""},
		{"a b", query.And{a, b}, ""},
		{"  a\t\u00a0b ", query.And{a, b}, "a b"},
		{"a AND b", query.And{a, b}, "a b"},
		{"a OR b", query.Or{a, b}, ""},
		{"a b OR c", query.Or{query.And{a, b}, c}, ""},
		{"(a b) OR c", query.Or{query.And{a, b}, c}, "a b OR c"},
		{"(a OR b) OR c", query.Or{query.Or{a, b}, c}, ""},
		{"(a b) c", query.And{query.And{a, b}, c}, ""},
		{"a (b OR c)", query.And{a, query.Or{b, c}}, ""},
		{"((a))", a, "a"},
		{"-a", query.Not{Node: a}, ""},
		{"NOT a", query.Not{Node: a}, "-a"},
		{"NOT a b", query.And{query.Not{Node: a}, b}, "-a b"},
		{"NOT NOT a", query.Not{Node: query.Not{Node: a}}, "-(-a)"},
		{"-(a b)", query.Not{Node: query.And{a, b}}, ""},
		{"NOT(a)", query.Not{Node: a}, "-a"},
		{"a or b and not c", query.And{a, query.Text("or"), b, query.Text("and"), query.Text("not"), c}, ""},
		{`"OR" -"NOT" ORDER`, query.And{query.Text("OR"), query.Not{Node: query.Text("NOT")}, query.Text("ORDER")}, ""},
		{"- a", query.And{query.Text("-"), a}, `"-" a`},
		{"--force", query.Text("--force"), `"--force"`},
		{"kube-proxy", query.Text("kube-proxy"), ""},

		{"service:checkout", is("service", "checkout"), ""},
		{`service:"two words"`, is("service", "two words"), ""},
		{`service:""`, is("service", ""), ""},
		{"-status:500", query.Not{Node: is("status", "500")}, ""},
		{"status:>=500", compare("status", query.GreaterOrEqual, "500"), ""},
		{"took:>200ms", compare("took", query.Greater, "200ms"), ""},
		{"size:<1.5MiB", compare("size", query.Less, "1.5MiB"), ""},
		{"size:<=7", compare("size", query.LessOrEqual, "7"), ""},
		{"status:(500 OR 503)", query.Or{is("status", "500"), is("status", "503")}, ""},
		{"status:500 OR status:503", query.Or{is("status", "500"), is("status", "503")}, "status:(500 OR 503)"},
		{"status:(500)", is("status", "500"), "status:500"},
		{"status:( 404 OR >=500 )", query.Or{is("status", "404"), compare("status", query.GreaterOrEqual, "500")},
			"status:(404 OR >=500)"},
		{"a -status:(500 OR 503)", query.And{a, query.Not{Node: query.Or{is("status", "500"), is("status", "503")}}}, ""},
		{"trace_id:*", glob("trace_id", "*"), ""},
		{"path:/api/*", glob("path", "/api/*"), ""},
		{"path:/api/", is("path", "/api/"), ""},
		{`name:"a*b"`, is("name", "a*b"), ""},
		{`name:a"*"`, is("name", `a"*"`), `name:"a\"*\""`},
		{`name:">5"`, is("name", ">5"), ""},
		{"http.status:200", is("http.status", "200"), ""},
		{"app.kubernetes.io/name:web", is("app.kubernetes.io/name", "web"), ""},
		{`"worker count":5`, is("worker count", "5"), ""},
		{`"level":"error"`, is("level", "error"), "level:error"},
		{`"a"://x*`, glob("a", "//x*"), ""},
		{"level:>=warn", compare("level", query.GreaterOrEqual, "warn"), ""},
		{"level:>=30", compare("level", query.GreaterOrEqual, "30"), ""},
		{"time:10:30", is("time", "10:30"), ""},
		{"host:web(a)", query.And{is("host", "web"), a}, "host:web a"},

		{"level=error", query.Text("level=error"), ""},
		{`msg="timed out" a`, query.And{query.Text(`msg="timed out"`), a}, `"msg=\"timed out\"" a`},
		{"https://example.com/a", query.Text("https://example.com/a"), `"https://example.com/a"`},
		{"std::io", query.Text("std::io"), `"std::io"`},
		{"10:30:05", query.Text("10:30:05"), `"10:30:05"`},

		{`/order-\d+ failed/`, query.Regex(`order-\d+ failed`), ""},
		{`/a\/b/ c`, query.And{query.Regex(`a\/b`), c}, ""},
		{"/api/v1", query.Text("/api/v1"), `"/api/v1"`},
		{"/api/v1/", query.Text("/api/v1/"), `"/api/v1/"`},
		{"//", query.Text("//"), `"//"`},

		{`pattern:"retrying payment <_> in <_>"`, query.Pattern("retrying payment <_> in <_>"), ""},
		{"pattern:(a OR b) c", query.And{query.Or{query.Pattern("a"), query.Pattern("b")}, c}, `pattern:("a" OR "b") c`},
		{`-pattern:x`, query.Not{Node: query.Pattern("x")}, `-pattern:"x"`},
	}
}

func TestParse(t *testing.T) {
	for _, tc := range parseCases() {
		t.Run(tc.text, func(t *testing.T) {
			got, err := query.Parse(tc.text)
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Root)
			printed := tc.printed
			if printed == "" {
				printed = tc.text
			}
			require.Equal(t, printed, got.Root.String())
		})
	}
}

func TestAnEmptySearchHasNoTree(t *testing.T) {
	for _, text := range []string{"", "  \t "} {
		got, err := query.Parse(text)
		require.NoError(t, err)
		require.Nil(t, got.Root)
		require.Empty(t, got.Tokens)
	}
}

func TestAnErrorSaysWhere(t *testing.T) {
	for text, want := range map[string]struct {
		at      string // the text that the error points to
		message string
	}{
		`a "timed out`:        {`"`, "This quote is not closed"},
		`a msg="timed out`:    {`"`, "This quote is not closed"},
		`a "b"c`:              {"c", "Put a space after the closing quote"},
		"a (b OR c":           {"(", "This bracket is not closed"},
		"a ) b":               {")", "This bracket closes nothing"},
		"main()":              {"()", "There is nothing between these brackets"},
		"a OR":                {"OR", "OR needs something on both sides"},
		"OR a":                {"OR", "OR needs something on both sides"},
		"a AND":               {"AND", "AND needs something on both sides"},
		"a NOT":               {"NOT", "NOT needs something after it"},
		"a status:":           {"status:", "A value is missing here. To find this text, put it in quotes"},
		"a status:>= b":       {"status:>=", "A value is missing here. To find this text, put it in quotes"},
		"status:>=many":       {"many", "many is not a number, a duration or a size"},
		"level:>=loud":        {"loud", "loud is not a level"},
		"status:(500 503)":    {"5", "Write OR between these values"},
		"status:(500 OR":      {"status:(500 OR", "A value is missing here. To find this text, put it in quotes"},
		"status:()":           {"()", "There is nothing between these brackets"},
		"status:((500))":      {"(", "Put a value here"},
		`/order-(\d+/`:        {`/order-(\d+/`, "This regular expression is not valid: missing closing )"},
		"a \xff b":            {"a \xff b", "This search is not valid UTF-8"},
		`pattern:>"<_> done"`: {`"<_> done"`, "A pattern can't be more or less than another one"},
	} {
		t.Run(text, func(t *testing.T) {
			got, err := query.Parse(text)
			var wrong *query.Error
			require.ErrorAs(t, err, &wrong)
			require.Equal(t, want.message, err.Error())
			if int(wrong.At.Start) < len(text) {
				require.Equal(t, want.at, text[wrong.At.Start:wrong.At.End])
			}
			require.Nil(t, got.Root)
			require.NotEmpty(t, got.Tokens)
		})
	}
}

// What a tree prints can be longer than what was read, and it must be read again.
func TestTheLimitsHoldForWhatATreePrints(t *testing.T) {
	_, err := query.Parse(`"` + strings.Repeat(`\q `, 5_000) + `"`)
	require.EqualError(t, err, "This search is too long")

	nested := "a b OR c"
	for range 32 {
		nested = "(" + nested + ") d OR e"
	}
	for _, text := range []string{
		nested,
		strings.Repeat("(", 63) + "pattern:(a OR b)" + strings.Repeat(" c)", 63),
		strings.Repeat("NOT ", 63) + "a",
	} {
		got, gotErr := query.Parse(text)
		require.NoError(t, gotErr)
		again, againErr := query.Parse(got.Root.String())
		require.NoError(t, againErr)
		require.Equal(t, got.Root, again.Root)
	}
}

// draw writes a letter for the kind of each byte of a search.
func draw(text string, tokens []scan.Span) string {
	letters := [...]byte{
		scan.KindText: 't', scan.KindKey: 'k', scan.KindPunct: ',', scan.KindKeyword: 'w', scan.KindLevel: 'l',
		scan.KindNumber: 'n', scan.KindDuration: 'd', scan.KindSize: 's',
	}
	out := make([]byte, len(text))
	for i := range out {
		out[i] = '.'
	}
	for _, token := range tokens {
		for i := token.Start; i < token.End; i++ {
			out[i] = letters[token.Kind]
		}
	}
	return string(out)
}

func TestTokensColorTheSearch(t *testing.T) {
	for _, tc := range [][2]string{
		{`status:>=500 took:>1s -"timed out" OR (a NOT /b+/)`, `kkkkkk,,,nnn.kkkk,,dd.wttttttttttt.ww.,t.www.tttt,`},
		{"level:(warn OR error) size:1MB", "kkkkk,,llll.ww.lllll,.kkkk,sss"},
		{`"a key":x`, "kkkkkkk,t"},
		{"status:>=abc (a", "kkkkkk,,,ttt.,t"}, // not valid, and still colored to its end
		{`a "b c`, "t.tttt"},
		{`a:b"*"`, `k,tttt`},
		{"a ) status:5", "t.,.kkkkkk,n"},
	} {
		got, _ := query.Parse(tc[0])
		require.Equal(t, tc[1], draw(tc[0], got.Tokens), tc[0])
	}
}
