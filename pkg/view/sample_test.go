package view_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

const pool = `
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: general
spec:
  weight: "10"
  template:
    spec:
      nodeClassRef: {name: default}
      requirements:
        - {key: karpenter.k8s.aws/instance-family, operator: In, values: [m7i, c7i, r7i]}
        - {key: karpenter.sh/capacity-type, operator: In, values: [spot]}
  limits: {cpu: 96, memory: lots}
status:
  resources: {cpu: "40"}
`

func readings(t *testing.T, viewFile, sample string) []view.Reading {
	t.Helper()
	read, issues := view.Decode([]byte(viewFile))
	require.Empty(t, issues)
	object, err := view.ParseObject([]byte(sample))
	require.NoError(t, err)
	return object.Read(read)
}

func TestReadSaysWhatTheSampleHasAtEachPath(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "good", "nodepool.yaml"))
	require.NoError(t, err)
	present, absent, unknown := view.StatePresent, view.StateAbsent, view.StateUnknown
	assert.Equal(t, []view.Reading{
		{
			Path: "/sections/0/items/0/value", Pointer: "/status/resources/cpu",
			State: present, Value: `"40"`, Note: "amount, cores",
		},
		{
			Path: "/sections/0/items/0/of", Pointer: "/spec/limits/cpu",
			State: present, Value: "96", Note: "amount, cores",
		},
		{
			Path: "/sections/0/items/1/value", Pointer: "/status/resources/memory",
			State: absent,
		},
		{
			Path: "/sections/0/items/1/of", Pointer: "/spec/limits/memory",
			State: unknown, Note: "a text, not an amount",
		},
		{
			Path: "/sections/1/rows/0/value", Pointer: "/spec/template/spec/nodeClassRef/name",
			State: present, Value: `"default"`, Note: "text",
		},
		{
			Path: "/sections/1/rows/1/value", Pointer: "/spec/weight",
			State: unknown, Note: "a text, not a number",
		},
		{
			Path: "/sections/2/items", Pointer: "/spec/template/spec/requirements",
			State: present, Note: "2 items",
		},
		{
			Path: "/sections/2/columns/0/value", Pointer: "/key",
			State: present, Value: `"karpenter.k8s.aws/instance-family"`, Note: "text, in 2 of 2 items",
		},
		{
			Path: "/sections/2/columns/1/value", Pointer: "/values",
			State: present, Value: `["m7i", "c7i", "r7i"]`, Note: "3 tags, in 2 of 2 items",
		},
	}, readings(t, string(data), pool))
}

// Each row of what a value says: nothing, another form, an amount that cannot be read.
func TestReadEachCell(t *testing.T) {
	cell := func(cell, value string) view.Reading {
		t.Helper()
		out := readings(t, minimal(facts(row("a", ", cell: "+cell))), "a: "+value+"\n")
		require.Len(t, out, 1)
		return out[0]
	}
	for _, test := range []struct {
		cell, value string
		state       view.State
		note        string
	}{
		{"text", "x", view.StatePresent, "text"},
		{"text", `""`, view.StatePresent, "text"},
		{"text", "null", view.StateAbsent, ""},
		{"text", "3", view.StateUnknown, "a number, not text"},
		{"text", "{b: 1}", view.StateUnknown, "an object, not text"},
		{"number", "3.5", view.StatePresent, "number"},
		{"number", ".inf", view.StateUnknown, "a number, not a number"},
		{"number", "true", view.StateUnknown, "true or false, not a number"},
		{"bool", "false", view.StatePresent, "bool"},
		{"bool", `"false"`, view.StateUnknown, "a text, not true or false"},
		{"age", `"2026-12-27T10:00:00Z"`, view.StatePresent, "age"},
		{"time", "2026-12-27T10:00:00Z", view.StatePresent, "time"},
		{"time", "yesterday", view.StateUnknown, "a text, not a time of RFC 3339"},
		{"'status', roles: {Ready: healthy}", "Ready", view.StatePresent, "status, healthy"},
		{"'status', roles: {Ready: healthy}", "Other", view.StatePresent, "status, no role"},
		{"quantity, unit: bytes", "384Gi", view.StatePresent, "amount, bytes"},
		{"quantity, unit: none", "3", view.StatePresent, "amount"},
		{"quantity, unit: cores", "1e400", view.StateUnknown, "a text, not an amount"},
		{"tags", "[a, b]", view.StatePresent, "2 tags"},
		{"tags", "[a, 1]", view.StateUnknown, "a tag is not a text"},
		{"tags", "x", view.StateUnknown, "a text, not a list or an object of texts"},
	} {
		got := cell(test.cell, test.value)
		assert.Equal(t, test.state, got.State, "%s of %s", test.cell, test.value)
		assert.Equal(t, test.note, got.Note, "%s of %s", test.cell, test.value)
	}
}

func TestReadThePathsOfASample(t *testing.T) {
	out := readings(t, minimal(facts(
		"      - {id: a, label: A, value: /metadata/annotations/acme.example~1team~0a}\n",
		"      - {id: b, label: B, value: /list/name}\n",
		"      - {id: c, label: C, value: /text/name}\n",
		"      - {id: d, label: D, value: /nothing/name}\n",
	)), `{metadata: {annotations: {"acme.example/team~a": blue}}, list: [1], text: x, nothing: null}`)
	require.Len(t, out, 4)
	assert.Equal(t, `"blue"`, out[0].Value)
	assert.Equal(t, "a list is on the way", out[1].Note)
	assert.Equal(t, "a text is on the way", out[2].Note)
	assert.Equal(t, view.StateAbsent, out[3].State)
}

// What may be secret is never in a reading.
func TestReadHidesWhatMayBeSecret(t *testing.T) {
	const mark = "hunter2hunter2hunter2"
	for name, test := range map[string]struct{ path, sample string }{
		"the name of the member":    {"/spec/adminPassword", "spec: {adminPassword: " + mark + "}"},
		"a name above it":           {"/spec/credentials/user", "spec: {credentials: {user: " + mark + "}}"},
		"a name with separators":    {"/spec/api-key", "spec: {api-key: " + mark + "}"},
		"the payload of the object": {"/data/a", "kind: ConfigMap\ndata: {a: " + mark + "}"},
		"an object of secrets":      {"/type", "kind: Secret\ntype: " + mark},
		"the name beside it":        {"/env/value", "env: {name: DB_PASSWORD, value: " + mark + "}"},
		"the shape of a value":      {"/a", "a: ghp_" + mark},
		"a URL with a user":         {"/a", "a: \"https://u:" + mark + "@example.com\""},
		"a URL with a query":        {"/a", "a: \"https://example.com/x?sig=" + mark + "\""},
		"a serialized object":       {"/a", `a: '{"x": "` + mark + `"}'`},
		"several lines":             {"/a", "a: \"x\\n" + mark + "\""},
		"a number under a password": {"/password", "password: 918273"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, cell := range []string{"text", "number", "tags"} {
				out := readings(t, minimal(facts("      - {id: a, label: A, value: "+test.path+", cell: "+cell+"}\n")), test.sample)
				require.Len(t, out, 1)
				assert.NotContains(t, out[0].Value+out[0].Note, mark, cell)
				assert.NotContains(t, out[0].Value+out[0].Note, "918273", cell)
				if cell == "text" && name != "a number under a password" {
					assert.Equal(t, view.StateHidden, out[0].State)
				}
			}
		})
	}
}

func TestReadHidesInTagsAndTables(t *testing.T) {
	const mark = "hunter2hunter2hunter2"
	tags := func(sample string) string {
		out := readings(t, minimal("  - {id: a, kind: tags, title: Tags, items: /a}\n"), sample)
		require.Len(t, out, 1)
		return out[0].Value
	}
	assert.Equal(t, `["--token", (hidden), "--v=2"]`, tags("a: [--token, "+mark+", --v=2]"))
	assert.Equal(t, `[(hidden)]`, tags("a: [--password="+mark+"]"))
	pairs := tags("a: {app: web, api-token: " + mark + "}")
	assert.Contains(t, pairs, `"app": "web"`)
	assert.Contains(t, pairs, `"api-token": (hidden)`)
	assert.NotContains(t, pairs, mark)
	assert.NotContains(t, tags("a: {ghp_"+mark+": x}"), mark)

	table := "  - id: env\n    kind: table\n    title: Env\n    items: /env\n    columns:\n" +
		"      - {id: name, title: Name, value: /name}\n      - {id: value, title: Value, value: /value}\n"
	out := readings(t, minimal(table), "env:\n  - {name: DB_PASSWORD, value: "+mark+"}\n  - {name: LEVEL, value: debug}\n")
	require.Len(t, out, 3)
	assert.Equal(t, `"debug"`, out[2].Value, "what another item has is shown")
	assert.Equal(t, "text, in 2 of 2 items", out[2].Note)
	out = readings(t, minimal(table), "env:\n  - {name: DB_PASSWORD, value: "+mark+"}\n")
	assert.Equal(t, view.StateHidden, out[2].State)
	assert.Empty(t, out[2].Value)

	out = readings(t, minimal(table), "env: []")
	assert.Equal(t, view.Reading{
		Path: "/sections/0/columns/0/value", Pointer: "/name", State: view.StateAbsent, Note: "in 0 of 0 items",
	}, out[1])
	out = readings(t, minimal(table), "env: [a, {name: x}]")
	assert.Equal(t, view.StateUnknown, out[0].State, "a list that holds a text is no list of objects")
	assert.Equal(t, "the list of the table is not known", out[1].Note)
}

func TestReadEscapesAndCutsAValue(t *testing.T) {
	out := readings(t, minimal(facts(row("a", ""))), "a: \"\\e[31m\\u202Eword "+strings.Repeat("x", 100)+"\"")
	require.Len(t, out, 1)
	assert.True(t, strings.HasPrefix(out[0].Value, `"\x1b[31m\u202eword x`), out[0].Value)
	assert.True(t, strings.HasSuffix(out[0].Value, `x"…`), out[0].Value)
	assert.Less(t, len(out[0].Value), 100)
}

func TestParseObjectRefuses(t *testing.T) {
	const mark = "s3cr3t"
	for name, sample := range map[string]string{
		"empty":          "",
		"a list":         "- a",
		"two documents":  "a: 1\n---\nb: 2\n",
		"an alias":       "a: &" + mark + " x\nb: *" + mark,
		"no anchor":      "b: *" + mark,
		"a repeated key": mark + ": 1\n" + mark + ": 2\n",
		"not yaml":       "a: \"" + mark,
		"not utf-8":      "a: \xff",
		"too large":      "a: " + strings.Repeat("x", view.MaxObjectBytes),
		"too deep":       "a: " + strings.Repeat("[", 1<<20),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := view.ParseObject([]byte(sample))
			require.Error(t, err)
			assert.NotContains(t, err.Error(), mark)
		})
	}
}

// A row whose cell could not be read is read as text: its file has an issue, and the sample is still looked up.
func TestReadAViewWithAnIssue(t *testing.T) {
	read, issues := view.Decode([]byte(minimal(facts(row("a", ", cell: link")))))
	require.Len(t, issues, 1)
	object, err := view.ParseObject([]byte("a: x"))
	require.NoError(t, err)
	assert.Equal(t, []view.Reading{
		{Path: "/sections/0/rows/0/value", Pointer: "/a", State: view.StatePresent, Value: `"x"`, Note: "text"},
	}, object.Read(read))
}

// A page draws at most 500 rows, and no more are read of a table.
func TestReadTheFirstRowsOfATable(t *testing.T) {
	table := "  - id: parts\n    kind: table\n    title: Parts\n    items: /a\n    columns:\n" +
		"      - {id: n, title: Name, value: /n}\n"
	out := readings(t, minimal(table), "a: ["+strings.Repeat("{},", 500)+"{n: last}]")
	require.Len(t, out, 2)
	assert.Equal(t, "501 items", out[0].Note)
	assert.Equal(t, view.StateAbsent, out[1].State)
	assert.Equal(t, "in 0 of the first 500 items", out[1].Note)
}
