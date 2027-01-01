package query_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/query"
	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// FuzzParse holds that a search is read to its end, valid or not, and that printing its tree and reading that gives the
// same tree.
func FuzzParse(f *testing.F) {
	for _, tc := range parseCases() {
		f.Add(tc.text)
	}
	for _, text := range []string{
		"(", ")", "a:", "a:>", "a:(", "a:(b", "a:(OR OR b)", `"`, `a"`, `"\`, "/(/", "-", "-)", "NOT", "\xff", "a:\u2003",
	} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		q, err := query.Parse(text)
		end := uint32(0)
		for _, token := range q.Tokens {
			inOrder := token.Start >= end && token.End > token.Start && int(token.End) <= len(text)
			require.True(t, inOrder, "%v in %q", token, text)
			require.Empty(t, strings.TrimSpace(text[end:token.Start]), "no token in %q", text)
			end = token.End
		}
		require.Empty(t, strings.TrimSpace(text[end:]), "no token in %q", text)
		if err != nil {
			require.Nil(t, q.Root)
			return
		}
		if q.Root == nil {
			require.Empty(t, strings.TrimSpace(text))
			return
		}
		again, err := query.Parse(q.Root.String())
		require.NoError(t, err, "%q printed %q", text, q.Root)
		require.Equal(t, q.Root, again.Root, "%q printed %q", text, q.Root)
	})
}

// plain is a line that was read, for the plainest way to test it: text with strings and regexp, and the fields one by
// one.
type plain struct {
	line   string
	r      *scan.Record
	fields map[string][]string
}

func (p plain) matches(n query.Node) bool {
	switch n := n.(type) {
	case query.And:
		return !slices.ContainsFunc(n, func(part query.Node) bool { return !p.matches(part) })
	case query.Or:
		return slices.ContainsFunc(n, p.matches)
	case query.Not:
		return !p.matches(n.Node)
	case query.Text:
		return regexp.MustCompile("(?i)" + regexp.QuoteMeta(string(n))).MatchString(p.line)
	case query.Regex:
		return regexp.MustCompile("(?i)" + string(n)).MatchString(p.line)
	case query.Pattern:
		expression := strings.ReplaceAll(regexp.QuoteMeta(string(n)), "<_>", ".*")
		message := p.r.Bytes([]byte(p.line), p.r.Message)
		return regexp.MustCompile(`(?s)\A` + expression + `\z`).Match(message)
	case query.Field:
		return p.hasField(n)
	}
	return n == nil
}

func (p plain) hasField(n query.Field) bool {
	if n.Name == "level" {
		if step := scan.Level([]byte(n.Value)); step != "" {
			return p.r.Level != "" && order(n.Op, float64(p.r.Level.Rank()), float64(step.Rank()))
		}
		if n.Glob && n.Value == "*" && p.r.Level != "" {
			return true
		}
	}
	return slices.ContainsFunc(p.fields[n.Name], func(value string) bool { return slowValue(n, value) })
}

func slowValue(n query.Field, value string) bool {
	if n.Glob {
		expression := strings.ReplaceAll(regexp.QuoteMeta(n.Value), `\*`, ".*")
		return regexp.MustCompile(`(?s)\A` + expression + `\z`).MatchString(value)
	}
	if n.Op == query.Equal {
		return value == n.Value
	}
	have, kind := scan.Number([]byte(value))
	want, as := scan.Number([]byte(n.Value))
	bytes := func(k scan.Kind) bool { return k == scan.KindNumber || k == scan.KindSize }
	return (kind == as || bytes(kind) && bytes(as)) && order(n.Op, have, want)
}

func order(op query.Op, a, b float64) bool {
	return op == query.Equal && a == b || op == query.Greater && a > b || op == query.GreaterOrEqual && a >= b ||
		op == query.Less && a < b || op == query.LessOrEqual && a <= b
}

// FuzzMatch holds that every part of a search finds the lines that the slow way finds.
func FuzzMatch(f *testing.F) {
	lines := []string{
		`{"level":"error","msg":"Payment timed out","status":502,"took":"1.2s","size":"2KiB","path":"/api/v1/pay"}`,
		`level=warn msg="retrying payment 481220 in 200ms" took=250ms user=ann tag=a tag=b empty=`,
		"I0101 17:19:02.113456       1 a.go:1] \"Finished syncing\" key=\"shop/web\" took=\"2ms\"",
		`192.0.2.10 - - [01/Jan/2027:17:19:02 +0000] "GET /a HTTP/1.1" 404 12 "-" "curl/8.5.0" 0.003`,
		"2027-01-01 17:19:02 ERROR cannot open a file",
	}
	for i, text := range []string{
		"payment", "-payment", "payment OR error", "status:>=404", "took:>200ms", "size:<1MB", "path:/a*", "tag:b",
		`empty:""`, "level:>=warn", "level:*", "level:30", `/\d+ in/`, `pattern:"retrying payment <_> in <_>"`,
		"-(status:502 took:*)", "client:*.2.*", "duration:<1s", "caller:a.go:1", "user:(ann OR bob)", "k",
	} {
		f.Add(text, lines[i%len(lines)])
		f.Add(text, lines[(i+1)%len(lines)])
	}
	f.Fuzz(func(t *testing.T, text, line string) {
		q, err := query.Parse(text)
		// The slow way folds more letters, such as the sign for kelvin, and replaces bytes that are not UTF-8.
		ascii := strings.IndexFunc(line+text, func(r rune) bool { return r > unicode.MaxASCII }) < 0
		if err != nil || !ascii || strings.Contains(line, "\x1b") || !utf8.ValidString(line) {
			return
		}
		keys, r := scan.NewKeys(), new(scan.Record)
		scan.NewScanner(keys).Scan([]byte(line), r)
		fields := map[string][]string{}
		for _, field := range r.Fields {
			name := keys.Name(field.Key)
			fields[name] = append(fields[name], string(r.Bytes([]byte(line), field.Value)))
		}
		want := plain{line, r, fields}.matches(q.Root)
		require.Equal(t, want, matches(t, text, line, query.Options{}), "%s on %q", text, line)
	})
}
