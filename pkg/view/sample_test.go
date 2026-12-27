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
			Path: "/sections/0/meters/0/value", Pointer: "/status/resources/cpu",
			State: present, Value: `"40"`, Note: "amount, cores",
		},
		{
			Path: "/sections/0/meters/0/of", Pointer: "/spec/limits/cpu",
			State: present, Value: "96", Note: "amount, cores",
		},
		{
			Path: "/sections/0/meters/1/value", Pointer: "/status/resources/memory",
			State: absent,
		},
		{
			Path: "/sections/0/meters/1/of", Pointer: "/spec/limits/memory",
			State: unknown, Note: "is a text, not an amount",
		},
		{
			Path: "/sections/1/rows/0/value", Pointer: "/spec/template/spec/nodeClassRef/name",
			State: present, Value: `"default"`, Note: "text",
		},
		{
			Path: "/sections/1/rows/1/value", Pointer: "/spec/weight",
			State: unknown, Note: "is a text, cell says number",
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
		if cell != "" {
			cell = ", cell: " + cell
		}
		out := readings(t, minimal(facts(row("a", cell))), "a: "+value+"\n")
		require.Len(t, out, 1)
		return out[0]
	}
	for _, test := range []struct {
		cell, value string
		state       view.State
		note        string
	}{
		// No cell is stated: any plain value is drawn as it stands.
		{"", "x", view.StatePresent, "text"},
		{"", "3", view.StatePresent, "number"},
		{"", "false", view.StatePresent, "bool"},
		{"", "null", view.StateAbsent, ""},
		{"", "{b: 1}", view.StateUnknown, "is an object, not a plain value"},
		{"", "[1]", view.StateUnknown, "is a list, not a plain value"},
		{"", ".nan", view.StateUnknown, "is a number that is not finite, not a plain value"},
		{"text", "x", view.StatePresent, "text"},
		{"text", `""`, view.StatePresent, "text"},
		{"text", "null", view.StateAbsent, ""},
		{"text", "3", view.StateUnknown, "is a number, cell says text"},
		{"text", "true", view.StateUnknown, "is true or false, cell says text"},
		{"text", "{b: 1}", view.StateUnknown, "is an object, cell says text"},
		{"number", "3.5", view.StatePresent, "number"},
		{"number", ".inf", view.StateUnknown, "is a number that is not finite, cell says number"},
		{"number", "true", view.StateUnknown, "is true or false, cell says number"},
		{"bool", "false", view.StatePresent, "bool"},
		{"bool", `"false"`, view.StatePresent, "bool"},
		{"bool", `"true"`, view.StatePresent, "bool"},
		{"bool", `"True"`, view.StateUnknown, "is a text, cell says bool"},
		{"", `"true"`, view.StatePresent, "text"},
		{"number, unit: percent", "40", view.StatePresent, "number, percent"},
		{"number, unit: percent", `"40"`, view.StateUnknown, "is a text, cell says number"},
		{"duration", "1m", view.StatePresent, "duration, 60 s"},
		{"duration", "720h", view.StatePresent, "duration, 2592000 s"},
		{"duration", "PT1M", view.StatePresent, "duration, 60 s"},
		{"duration", "Never", view.StateUnknown, "is a text that is no duration, cell says duration"},
		{"duration", "30", view.StateUnknown, "is a number with no unit: write unit: seconds"},
		{"duration, unit: seconds", "30", view.StatePresent, "duration, 30 s"},
		{"duration, unit: seconds", "1m", view.StatePresent, "duration, 60 s"},
		{"duration, unit: seconds", `"30"`, view.StateUnknown, "is a text that is no duration, cell says duration"},
		{"quantity, unit: seconds", "30", view.StatePresent, "amount, seconds"},
		{"quantity, unit: seconds", "1m", view.StateUnknown,
			"is a text with a suffix, which under unit seconds is ambiguous: write cell: duration"},
		{"quantity, unit: seconds", "720h", view.StateUnknown,
			"is a text with a suffix, which under unit seconds is ambiguous: write cell: duration"},
		// A date that is not quoted is the text that a host reads.
		{"", "2026-12-27", view.StatePresent, "text"},
		{"time", "2026-12-27", view.StateUnknown, "is a text that is no time of RFC 3339, cell says time"},
		{"text", "2026-12-27T10:00:00Z", view.StatePresent, "text"},
		{"age", `"2026-12-27T10:00:00Z"`, view.StatePresent, "age"},
		{"time", "2026-12-27T10:00:00Z", view.StatePresent, "time"},
		{"time", "yesterday", view.StateUnknown, "is a text that is no time of RFC 3339, cell says time"},
		{"time", `"2026-12-27T10:00:00,5Z"`, view.StateUnknown, "is a text that is no time of RFC 3339, cell says time"},
		{"age", `"2026-12-27T1:00:00Z"`, view.StateUnknown, "is a text that is no time of RFC 3339, cell says age"},
		{"'status', roles: {Ready: healthy}", "Ready", view.StatePresent, "status, healthy"},
		{"'status', roles: {Ready: healthy}", "Other", view.StatePresent, "status, no role"},
		{"quantity, unit: bytes", "384Gi", view.StatePresent, "amount, bytes"},
		{"quantity, unit: none", "3", view.StatePresent, "amount"},
		{"quantity, unit: cores", "1e400", view.StateUnknown, "is a text that is no amount, cell says quantity"},
		{"tags", "[a, b]", view.StatePresent, "2 tags"},
		{"tags", "[a, 1]", view.StateUnknown, "a tag is not a text"},
		{"tags", "x", view.StateUnknown, "is a text, cell says tags"},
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
			for _, cell := range []string{"", ", cell: text", ", cell: number", ", cell: tags"} {
				out := readings(t, minimal(facts("      - {id: a, label: A, value: "+test.path+cell+"}\n")), test.sample)
				require.Len(t, out, 1)
				assert.NotContains(t, out[0].Value+out[0].Note, mark, cell)
				assert.NotContains(t, out[0].Value+out[0].Note, "918273", cell)
				if cell == ", cell: text" && name != "a number under a password" {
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
	assert.Equal(t, `"\x1b[31m\u202eword `+strings.Repeat("x", 29)+`"…`, out[0].Value, "the first 40 characters")
	assert.Equal(t, "text, 111 characters", out[0].Note)
}

func TestReadShowsWholeValuesWhenAsked(t *testing.T) {
	long, secret := strings.Repeat("é", 100), "ghp_"+strings.Repeat("a", 30)
	read, issues := view.Decode([]byte(minimal(facts(row("a", ""),
		"      - {id: b, label: B, value: /list, cell: tags}\n",
		"      - {id: c, label: C, value: /password}\n"))))
	require.Empty(t, issues)
	sample := "a: " + long + "\nlist: [a, b, c, d, e, f, g, " + long + ", " + secret + "]\npassword: " + long + "\n"
	object, err := view.ParseObject([]byte(sample))
	require.NoError(t, err)

	short := object.Read(read)
	require.Len(t, short, 3)
	assert.Equal(t, `"`+strings.Repeat("é", 40)+`"…`, short[0].Value)
	assert.Equal(t, `["a", "b", "c", "d", "e", "f", …]`, short[1].Value)
	assert.Equal(t, "9 tags", short[1].Note)

	object.WholeValues = true
	whole := object.Read(read)
	assert.Equal(t, `"`+long+`"`, whole[0].Value)
	assert.Equal(t, "text", whole[0].Note)
	assert.Equal(t, `["a", "b", "c", "d", "e", "f", "g", "`+long+`", (hidden)]`, whole[1].Value)
	assert.Equal(t, view.StateHidden, whole[2].State, "asking for whole values shows nothing that is hidden")
}

// The tags of one reading share its 40 characters.
func TestReadCutsTags(t *testing.T) {
	out := readings(t, minimal("  - {id: a, kind: tags, title: Tags, items: /a}\n"),
		"a: ["+strings.Repeat("x", 30)+", "+strings.Repeat("y", 30)+", z]")
	require.Len(t, out, 1)
	assert.Equal(t, `["`+strings.Repeat("x", 30)+`", "`+strings.Repeat("y", 10)+`"…, …]`, out[0].Value)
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

// A row whose cell could not be read is read as one that states none: its file has an issue, and the sample is still
// looked up.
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

// Inside tags a value is hidden by the same rules as under a path of its own.
func TestReadHidesAssignmentsAndPairs(t *testing.T) {
	const mark = "hunter2"
	table := "  - id: parts\n    kind: table\n    title: Parts\n    items: /parts\n    columns:\n" +
		"      - {id: env, title: Env, value: /env, cell: tags}\n"
	for name, test := range map[string]struct{ sample, path string }{
		"a name beside the value": {"{name: DB_PASSWORD, value: " + mark + "}", "/env"},
		"an assignment":           {"[DB_PWD=" + mark + "]", "/env"},
		"an assigned flag":        {"[--client-key=" + mark + "]", "/env"},
		"an assigned label":       {"{a: dbPwd=" + mark + "}", "/env"},
	} {
		t.Run(name, func(t *testing.T) {
			views := minimal(
				"  - {id: a, kind: tags, title: Tags, items: "+test.path+"}\n",
				facts(row("a", ", cell: tags"))+"      - {id: b, label: B, value: "+test.path+", cell: tags}\n",
				table)
			out := readings(t, views, "{env: "+test.sample+", a: "+test.sample+", parts: [{env: "+test.sample+"}]}")
			require.Len(t, out, 5)
			for _, reading := range out {
				assert.NotContains(t, reading.Value, mark, reading.Path)
			}
		})
	}
}

// A key of digits is a key of an object. Where there is a list, it would be an index, which a path has not.
func TestReadAKeyOfDigits(t *testing.T) {
	view1 := minimal(facts("      - {id: a, label: A, value: /status/ports/8080}\n",
		"      - {id: b, label: B, value: /spec/list/0}\n"))
	out := readings(t, view1, "{status: {ports: {\"8080\": open}}, spec: {list: [a]}}")
	require.Len(t, out, 2)
	assert.Equal(t, `"open"`, out[0].Value)
	assert.False(t, out[0].Refused)
	assert.Equal(t, view.StateUnknown, out[1].State)
	assert.True(t, out[1].Refused)
	assert.Equal(t, "a list is on the way, and a path has no index", out[1].Note)
}

func TestUnfit(t *testing.T) {
	read, issues := view.Decode([]byte(minimal(facts(row("a", "")))))
	require.Empty(t, issues)
	of := func(resourceType, sample string) *view.Unfit {
		t.Helper()
		read.Type = resourceType
		object, err := view.ParseObject([]byte(sample))
		require.NoError(t, err)
		return object.Unfit(read, object.Read(read))
	}
	for _, fits := range [][2]string{
		{"k8s:karpenter.sh/nodepools", "{apiVersion: karpenter.sh/v1, kind: NodePool, a: x}"},
		{"k8s:/pods", "{apiVersion: v1, kind: Pod, a: x}"},
		{"k8s:/endpoints", "{apiVersion: v1, kind: Endpoints, a: x}"},
		{"k8s:networking.k8s.io/ingresses", "{apiVersion: networking.k8s.io/v1, kind: Ingress, a: x}"},
		{"k8s:networking.k8s.io/networkpolicies", "{apiVersion: networking.k8s.io/v1, kind: NetworkPolicy, a: x}"},
		{"k8s:gateway.networking.k8s.io/gateways", "{apiVersion: gateway.networking.k8s.io/v1, kind: Gateway, a: x}"},
		{"elbv2::v1::LoadBalancer", "{a: x}"},
		// A type that names no group says nothing of an apiVersion and a kind.
		{"helm:releases", "{apiVersion: v1, kind: Secretive, a: x}"},
		// A plural need not follow English: the group is right and the paths are there.
		{"k8s:metrics.k8s.io/pods", "{apiVersion: metrics.k8s.io/v1beta1, kind: PodMetrics, a: x}"},
		{"run", "{a: x}"},
	} {
		assert.Nil(t, of(fits[0], fits[1]), "%s of %s", fits[0], fits[1])
	}
	for _, other := range [][2]string{
		{"k8s:karpenter.sh/nodepool", "{apiVersion: karpenter.sh/v1, kind: NodePool, a: x}"},
		{"k8s:karpenter.sh/nodeclaims", "{apiVersion: karpenter.sh/v1, kind: NodePool, b: x}"},
		{"k8s:apps/deployments", "{apiVersion: v1, kind: Deployment, a: x}"},
	} {
		unfit := of(other[0], other[1])
		require.NotNil(t, unfit, "%s of %s", other[0], other[1])
		assert.Contains(t, unfit.Issue.Message, "apiVersion and kind", "%s of %s", other[0], other[1])
	}
	nothing := of("k8s:/pods", "{apiVersion: v1, kind: Pod}")
	require.NotNil(t, nothing)
	assert.Contains(t, nothing.Issue.Message, "nothing at any path")
	assert.False(t, nothing.MayBeOther, "the sample says it is of the type: the paths are wrong")
	require.NotNil(t, of("run", "{b: x}"))
	assert.True(t, of("run", "{b: x}").MayBeOther)
}
