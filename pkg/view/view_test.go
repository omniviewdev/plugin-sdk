package view_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

//nolint:gochecknoglobals // A test flag.
var update = flag.Bool("update", false, "rewrite testdata/bad.golden")

func corpus(t testing.TB, folder string) []view.File {
	t.Helper()
	names, err := filepath.Glob(filepath.Join("testdata", folder, "*.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, names)
	files := make([]view.File, len(names))
	for i, name := range names {
		data, readErr := os.ReadFile(name)
		require.NoError(t, readErr)
		files[i] = view.File{Name: filepath.Base(name), Data: data}
	}
	return files
}

func TestCorpusGoodFilesHaveNoIssue(t *testing.T) {
	for _, file := range corpus(t, "good") {
		read, issues := view.Decode(file.Data)
		assert.Empty(t, issues, file.Name)
		assert.NotEmpty(t, read.Type, file.Name)
		assert.NotEmpty(t, read.Sections, file.Name)
	}
}

// Every bad file is refused with the issues of bad.golden. Run `go test ./pkg/view -update` to rewrite it.
func TestCorpusBadFilesHaveTheirIssues(t *testing.T) {
	var got strings.Builder
	for _, file := range corpus(t, "bad") {
		_, issues := view.Decode(file.Data)
		assert.NotEmpty(t, issues, file.Name)
		for _, issue := range issues {
			issue.File = file.Name
			got.WriteString(issue.String() + "\n")
		}
	}
	golden := filepath.Join("testdata", "bad.golden")
	if *update {
		require.NoError(t, os.WriteFile(golden, []byte(got.String()), 0o644))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	assert.Equal(t, string(want), got.String())
}

func TestDecodeGivesTheViewOfTheFile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "good", "nodepool.yaml"))
	require.NoError(t, err)
	read, issues := view.Decode(data)
	require.Empty(t, issues)
	assert.Equal(t, "kubernetes", read.Provider)
	assert.Equal(t, "k8s:karpenter.sh/nodepools", read.Type)
	require.Len(t, read.Sections, 5)
	assert.Equal(t, view.Meter{
		ID: "cpu", Label: "CPU", Value: "/status/resources/cpu", Of: "/spec/limits/cpu", Unit: unit.Cores,
	}, read.Sections[0].Meters[0])
	assert.Empty(t, read.Sections[1].Rows[0].Cell, "a row that states no cell has none")
	assert.Equal(t, view.Path("/spec/template/spec/requirements"), read.Sections[2].Items)
	assert.Equal(t, view.CellTags, read.Sections[2].Columns[1].Cell)
	assert.Equal(t, view.SectionFields, read.Sections[4].Kind)
}

func TestPathKeys(t *testing.T) {
	assert.Equal(t, resourcev2.FieldPath{"metadata", "annotations", "a.b/c~d", "~1"},
		view.Path("/metadata/annotations/a.b~1c~0d/~01").Keys())
	assert.Nil(t, view.Path("").Keys())
	assert.Nil(t, view.Path("spec").Keys())
}

// minimal is a good view with these sections.
func minimal(sections ...string) string {
	return "format: omniview.view/v1\nkind: detail\ntype: acme::v1::Widget\nsections:\n" + strings.Join(sections, "")
}

func fields(id string) string { return "  - {id: " + id + ", kind: fields}\n" }

func facts(rows ...string) string {
	return "  - id: state\n    kind: facts\n    title: State\n    rows:\n" + strings.Join(rows, "")
}

func row(id, rest string) string {
	return "      - {id: " + id + ", label: A, value: /a" + rest + "}\n"
}

func repeat(n int, of func(i int) string) string {
	var out strings.Builder
	for i := range n {
		out.WriteString(of(i))
	}
	return out.String()
}

func messages(t *testing.T, data string) []string {
	t.Helper()
	_, issues := view.Decode([]byte(data))
	out := make([]string, len(issues))
	for i, issue := range issues {
		out[i] = issue.Path + " " + issue.Message
	}
	return out
}

func TestLimitsAtTheirEdge(t *testing.T) {
	name := func(i int) string { return "n" + strconv.Itoa(i) }
	sectionsOf := func(n int) string {
		return minimal(repeat(n, func(i int) string {
			return "  - {id: " + name(i) + ", kind: tags, title: Tags, items: /a}\n"
		}))
	}
	rowsOf := func(n int) string { return minimal(facts(repeat(n, func(i int) string { return row(name(i), "") }))) }
	metersOf := func(n int) string {
		return minimal("  - id: load\n    kind: meters\n    title: Load\n    meters:\n" +
			repeat(n, func(i int) string { return row(name(i), "") }))
	}
	columnsOf := func(n int) string {
		return minimal("  - id: parts\n    kind: table\n    title: Parts\n    items: /a\n    columns:\n" +
			repeat(n, func(i int) string { return "      - {id: " + name(i) + ", title: A, value: /a}\n" }))
	}
	titled := func(title string) string {
		return minimal("  - {id: a, kind: tags, title: \"" + title + "\", items: /a}\n")
	}
	identified := func(id string) string { return minimal(fields(id)) }
	typed := func(n int) string {
		return "format: omniview.view/v1\nkind: detail\ntype: k8s:/" + strings.Repeat("t", n-len("k8s:/")) +
			"\nsections:\n" + fields("a")
	}
	represented := func(list string) string {
		return "format: omniview.view/v1\nkind: detail\ntype: k8s:/a\nrepresentations: [" + list +
			"]\nsections:\n" + fields("a")
	}
	representations := func(n int) string {
		return represented(strings.TrimSuffix(repeat(n, func(i int) string { return name(i) + "," }), ","))
	}
	pathed := func(path string) string {
		return minimal("  - {id: a, kind: tags, title: Tags, items: " + path + "}\n")
	}
	worded := func(word int) string {
		return minimal(facts(row("a", ", cell: status, roles: {"+strings.Repeat("w", word)+": info}")))
	}
	roles := func(n int) string {
		return minimal(facts(row("a", ", cell: status, roles: {"+strings.TrimSuffix(
			repeat(n, func(i int) string { return name(i) + ": info," }), ",")+"}")))
	}
	sized := func(n int) string {
		base := minimal(fields("a")) + "#"
		return base + strings.Repeat("x", n-len(base))
	}
	for limit, edge := range map[string]struct{ at, over string }{
		"file bytes":             {sized(view.MaxFileBytes), sized(view.MaxFileBytes + 1)},
		"sections":               {sectionsOf(16), sectionsOf(17)},
		"rows":                   {rowsOf(32), rowsOf(33)},
		"items":                  {metersOf(32), metersOf(33)},
		"columns":                {columnsOf(8), columnsOf(9)},
		"title units":            {titled(strings.Repeat("é", 24)), titled(strings.Repeat("é", 25))},
		"title astral units":     {titled(strings.Repeat("𝔸", 12)), titled(strings.Repeat("𝔸", 12) + "a")},
		"title words":            {titled("a b c"), titled("a b c d")},
		"id bytes":               {identified(strings.Repeat("i", 64)), identified(strings.Repeat("i", 65))},
		"type bytes":             {typed(256), typed(257)},
		"representations":        {representations(16), representations(17)},
		"representation bytes":   {represented(strings.Repeat("v", 256)), represented(strings.Repeat("v", 257))},
		"path segments":          {pathed(strings.Repeat("/a", 16)), pathed(strings.Repeat("/a", 17))},
		"path segment bytes":     {pathed("/" + strings.Repeat("k", 256)), pathed("/" + strings.Repeat("k", 257))},
		"status word bytes":      {worded(128), worded(129)},
		"status words of a cell": {roles(64), roles(65)},
	} {
		t.Run(limit, func(t *testing.T) {
			assert.Empty(t, messages(t, edge.at), "at the limit")
			assert.Len(t, messages(t, edge.over), 1, "over the limit")
		})
	}
}

func TestCheckHoldsTheLimitsOfAPluginsFiles(t *testing.T) {
	file := func(name, resourceType string, size int) view.File {
		data := "format: omniview.view/v1\nkind: detail\ntype: " + resourceType + "\nsections:\n" + fields("a") + "#"
		if size > 0 {
			data += strings.Repeat("x", size-len(data))
		}
		return view.File{Name: name, Data: []byte(data)}
	}
	many := func(n, size int) []view.File {
		files := make([]view.File, n)
		for i := range files {
			files[i] = file("v"+strconv.Itoa(i)+".yaml", "k8s:/t"+strconv.Itoa(i), size)
		}
		return files
	}
	check := func(files []view.File) []view.Issue {
		_, issues := view.Check("", files)
		return issues
	}
	assert.Empty(t, check(many(view.MaxViews, 0)))
	over := many(view.MaxViews+1, 0)
	// The seventeenth file is named and not read: what is wrong in it is not looked for.
	over[view.MaxViews].Data = []byte("not: a view")
	results, issues := view.Check("", over)
	require.Len(t, issues, 1)
	assert.Equal(t, "v16.yaml", issues[0].File)
	assert.Contains(t, issues[0].Message, "at most 16 view files: this one is not read")
	assert.True(t, results[view.MaxViews-1].OK)
	assert.False(t, results[view.MaxViews].OK)
	assert.Empty(t, results[view.MaxViews].View.Sections)

	four := many(4, view.MaxFileBytes)
	assert.Empty(t, check(four), "256 KiB together")
	results, issues = view.Check("", append(four, file("v4.yaml", "k8s:/t4", 0)))
	require.Len(t, issues, 1)
	assert.Equal(t, "v4.yaml", issues[0].File)
	assert.False(t, results[4].OK)
	assert.Empty(t, results[4].View.Sections)

	results, issues = view.Check("", []view.File{file("a.yaml", "k8s:/a", 0), file("b.yaml", "k8s:/a", 0)})
	require.Len(t, results, 2)
	assert.True(t, results[0].OK)
	assert.False(t, results[1].OK)
	require.Len(t, issues, 1)
	assert.Equal(t, view.Issue{
		File: "b.yaml", Line: 3, Path: "/type",
		Message: "A plugin has one view of a type, and another file has the view of this one.",
		Hint:    "Join the sections into a.yaml and remove this file.",
	}, issues[0])

	other := file("b.yaml", "k8s:/a", 0)
	other.Data = append([]byte("provider: other\n"), other.Data...)
	assert.Empty(t, check([]view.File{file("a.yaml", "k8s:/a", 0), other}), "one type of each provider")
}

func TestEveryProblemAtOnceUpToTheLimit(t *testing.T) {
	bad := func(n int) string {
		return minimal(facts(repeat(n, func(i int) string {
			return "      - {id: a" + strconv.Itoa(i) + ", label: A, value: a}\n"
		})))
	}
	// The sixty-fifth problem is the one of the rows: there are more than 32.
	_, issues := view.Decode([]byte(bad(64)))
	require.Len(t, issues, view.MaxIssues+1)
	assert.Equal(t, view.Issue{Message: "and 1 more", More: 1}, issues[view.MaxIssues])
	assert.Equal(t, "/sections/0/rows/0/value", issues[1].Path)
	_, issues = view.Decode([]byte(bad(63)))
	assert.Len(t, issues, view.MaxIssues)
}

// A file whose problems are all left out of the list is still not good, and is named.
func TestCheckNamesTheFilesThatItCouldNotList(t *testing.T) {
	bad := minimal(facts(repeat(65, func(i int) string {
		return "      - {id: a" + strconv.Itoa(i) + ", label: A, value: a}\n"
	})))
	good := minimal(fields("a"))
	results, issues := view.Check("", []view.File{
		{Name: "a.yaml", Data: []byte(bad)},
		{Name: "b.yaml", Data: []byte("format: omniview.view/v1\nkind: detail\ntype: k8s:/b\n")},
		{Name: "c.yaml", Data: []byte(strings.Replace(good, "acme::v1::Widget", "k8s:/c", 1))},
	})
	require.Len(t, issues, view.MaxIssues+1, "one limit for all the files")
	require.Len(t, results, 3)
	assert.False(t, results[0].OK)
	assert.False(t, results[1].OK, "its issue is not listed")
	assert.True(t, results[2].OK)
	last := issues[view.MaxIssues]
	assert.True(t, strings.HasSuffix(last.Message, ", among them every problem of b.yaml"), last.Message)
}

// An issue is written to logs: nothing that the file chose is in it.
func TestAnIssueQuotesNothingOfTheFile(t *testing.T) {
	const mark = "s3cr3t"
	for name, data := range map[string]string{
		"values": "format: omniview.view/v1\nkind: " + mark + "\ntype: \"" + mark + " *\"\nprovider: " + mark +
			"_\nrepresentations: [" + mark + ", " + mark + "]\nsections:\n  - {id: " + mark + " x, kind: " + mark + "}\n",
		"members": "format: omniview.view/v1\n" + mark + ": " + mark + "\nsections:\n  - {" + mark + ": 1}\n",
		"words": minimal(facts(row("a", ", cell: "+mark+", unit: "+mark+", roles: {"+mark+": "+mark+"}"),
			"      - {id: b, label: "+mark+" a b c, value: "+mark+", cell: status, roles: {"+mark+": "+mark+"}}\n")),
		"duplicate key":  minimal("  - {" + mark + ": 1, " + mark + ": 2}\n"),
		"alias":          mark + ": &" + mark + " x\nb: *" + mark + "\n",
		"unknown anchor": "a: *" + mark + "\n",
		"tag":            "a: !" + mark + " x\n",
		"nested":         mark + ": {" + mark + ": " + strings.Repeat("[", 40) + strings.Repeat("]", 40) + "}\n",
		"not yaml":       "a: \"" + mark + "\n\t- " + mark + ": [",
		"format":         "format: " + mark + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, issues := view.Decode([]byte(data))
			require.NotEmpty(t, issues)
			for _, issue := range issues {
				assert.NotContains(t, issue.String(), mark)
			}
		})
	}
}

func hostile() map[string]string {
	var laughs strings.Builder
	laughs.WriteString("a: &a [x,x,x,x,x,x,x,x,x]\n")
	for i := 'b'; i <= 'j'; i++ {
		previous := "*" + string(i-1)
		fmt.Fprintf(&laughs, "%c: &%c [%s%s]\n", i, i, strings.Repeat(previous+",", 8), previous)
	}
	full := func(unit string) string { return strings.Repeat(unit, view.MaxFileBytes/len(unit)) }
	return map[string]string{
		"billion laughs": laughs.String(),
		"deep flow":      "a: " + strings.Repeat("[", view.MaxFileBytes-3),
		"deep maps":      "a: " + full("{a: "),
		"deep block":     full("- "),
		"huge":           strings.Repeat("a: b\n", 4<<20),
		"wide":           "a: [" + full("a,") + "]",
		"many keys":      "a: {" + full("a,") + "}",
		"many sections":  "format: omniview.view/v1\nsections: [" + strings.Repeat("{},", 20000) + "]\n",
		"many members": "format: omniview.view/v1\n" + repeat(5000, func(i int) string {
			return "m" + strconv.Itoa(i) + ": 1\n"
		}),
		"comments":      full("#\n"),
		"invalid utf-8": "format: \xff\xfe",
		"utf-16":        "\xff\xfea\x00:\x00 \x00b\x00",
		"nul":           "a: \x00",
		"long scalar":   "format: omniview.view/v1\ntype: \"" + full("\\u0041") + "\"\n",
	}
}

func TestHostileFilesAreRefusedFast(t *testing.T) {
	for name, data := range hostile() {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			_, issues := view.Decode([]byte(data))
			// A wide bound: the budget of 5 ms is measured by the benchmark, not on a busy runner.
			assert.Less(t, time.Since(start), 2*time.Second)
			assert.NotEmpty(t, issues)
			assert.LessOrEqual(t, len(issues), view.MaxIssues+1)
		})
	}
}

type catalog map[[2]string][]string

func (c catalog) Representations(provider, resourceType string) ([]string, bool) {
	found, ok := c[[2]string{provider, resourceType}]
	return found, ok
}

func TestResolve(t *testing.T) {
	types := catalog{{"kubernetes", "acme::v1::Widget"}: {"v1"}}
	of := view.View{Provider: "kubernetes", Type: "acme::v1::Widget"}
	assert.Empty(t, view.Resolve(of, types))
	of.Representations = []string{"v2", "v1"}
	assert.Empty(t, view.Resolve(of, types), "one of them is served")
	of.Representations = []string{"v2"}
	require.Len(t, view.Resolve(of, types), 1)
	assert.Equal(t, "/representations", view.Resolve(of, types)[0].Path)
	of.Provider = ""
	require.Len(t, view.Resolve(of, types), 1)
	assert.Equal(t, "/type", view.Resolve(of, types)[0].Path)
}

func TestParseAmount(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "amounts.json"))
	require.NoError(t, err)
	var cases struct {
		Amounts      map[string]float64 `json:"amounts"`
		Not          []string           `json:"not"`
		NotInSeconds []string           `json:"notInSeconds"`
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	for text, want := range cases.Amounts {
		got, ok := view.ParseAmount(text, unit.Cores)
		assert.True(t, ok, "%q", text)
		assert.InEpsilon(t, want+1, got+1, 1e-15, "%q", text)
	}
	for _, text := range cases.Not {
		_, ok := view.ParseAmount(text, unit.None)
		assert.False(t, ok, "%q", text)
	}
	require.NotEmpty(t, cases.NotInSeconds)
	for _, text := range cases.NotInSeconds {
		_, ok := view.ParseAmount(text, unit.Seconds)
		assert.False(t, ok, "%q", text)
	}
	got, ok := view.ParseAmount("1.5e3", unit.Seconds)
	assert.True(t, ok)
	assert.InEpsilon(t, 1500, got, 1e-15)
}

func TestParseDuration(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "durations.json"))
	require.NoError(t, err)
	var cases struct {
		Seconds map[string]float64 `json:"seconds"`
		Not     []string           `json:"not"`
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	for text, want := range cases.Seconds {
		got, ok := view.ParseDuration(text)
		assert.True(t, ok, "%q", text)
		assert.InDelta(t, want, got, 1e-9, "%q", text)
	}
	for _, text := range cases.Not {
		_, ok := view.ParseDuration(text)
		assert.False(t, ok, "%q", text)
	}
}

func TestParseTime(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "times.json"))
	require.NoError(t, err)
	var cases struct {
		Milliseconds map[string]int64 `json:"milliseconds"`
		Not          []string         `json:"not"`
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases.Milliseconds)
	for text, want := range cases.Milliseconds {
		got, ok := view.ParseTime(text)
		assert.True(t, ok, "%q", text)
		assert.Equal(t, want, got.UnixMilli(), "%q", text)
	}
	require.NotEmpty(t, cases.Not)
	for _, text := range cases.Not {
		_, ok := view.ParseTime(text)
		assert.False(t, ok, "%q", text)
	}
}

// What is wrong is said in a sentence of this package, with no word of the file.
func TestDecodeSaysWhatIsWrongInTheYAML(t *testing.T) {
	const mark = "s3cr3t"
	for text, fault := range map[string]string{
		"a: 1\nb: " + mark + ": d\n":        `a ":" stands where no value can start`,
		"a:\n\tb: " + mark + "\n":           "a tab indents a line",
		"a: @" + mark + "\n":                "a value starts with a character such as @",
		"a: \"" + mark + "\n":               "a quoted text is not closed",
		"a: '" + mark + "\n---\n":           "a quoted text is not closed before a --- line",
		"a: [" + mark + "\n":                "a [ ] list is not closed",
		"a: {b: " + mark + "\n":             "a { } mapping is not closed",
		"a: 1\n" + mark + "\nc: 2\n":        `a key has no ":" after it`,
		"a:\n  - b\n  " + mark + ": 1\n":    "a line does not start with - as the items do",
		"a: [\n":                            "a value is missing",
		"a: \"\\q" + mark + "\"\n":          "starts no escape",
		"a: " + mark + "\x00\n":             "the file holds a control character",
		"a: " + mark + "\n- b\n":            "a line is indented or starts unlike the others",
		"%YAML 1.1\n%YAML 1.1\n---\na: 1\n": "",
	} {
		_, issues := view.Decode([]byte(text))
		require.Len(t, issues, 1, "%q", text)
		assert.NotContains(t, issues[0].String(), mark, "%q", text)
		assert.Contains(t, issues[0].Message, "The file is not valid YAML", "%q", text)
		assert.Contains(t, issues[0].Message, fault, "%q", text)
	}
}

func TestForeign(t *testing.T) {
	_, foreign := view.Foreign("acme", view.View{})
	assert.False(t, foreign, "a type of the plugin's own")
	_, foreign = view.Foreign("acme", view.View{Provider: "acme"})
	assert.False(t, foreign, "the plugin named as provider")
	other, foreign := view.Foreign("acme", view.View{Provider: "other"})
	require.True(t, foreign)
	assert.Equal(t, "/provider", other.Path)
	unknown, foreign := view.Foreign("", view.View{Provider: "other"})
	require.True(t, foreign, "nothing says that it is the plugin's own")
	assert.NotEqual(t, other.Message, unknown.Message)
}

// Text after a quoted text is not a fault of indentation, and the line that is named is that of its section.
func TestDecodeSaysWhatFollowsAQuotedText(t *testing.T) {
	_, issues := view.Decode([]byte(minimal("  - id: a\n    kind: tags\n    title: \"Cost\" per hour\n    items: /a\n")))
	require.Len(t, issues, 1)
	assert.Equal(t, 5, issues[0].Line)
	assert.Contains(t, issues[0].Message, "or text follows a quoted text, a ] or a }")
	assert.Equal(t, "Align the members, or put the whole text in quotes.", issues[0].Hint)
}
