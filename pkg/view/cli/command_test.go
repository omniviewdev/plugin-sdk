package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/view/cli"
)

func run(args ...string) (int, string, string) {
	var out, diagnostics bytes.Buffer
	command := cli.NewCommand()
	command.SetArgs(args)
	command.SetOut(&out)
	command.SetErr(&diagnostics)
	status := cliexit.Render(args, &out, &diagnostics, command.Execute())
	return status, out.String(), diagnostics.String()
}

func write(t *testing.T, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o755))
	require.NoError(t, os.WriteFile(name, []byte(content), 0o600))
}

// unchecked is the warning of a view whose type nothing has confirmed, as a line and as a finding of JSON.
func unchecked(file string) string {
	return file + ": warning: /type: Not checked: the type. Fix: Compare it with the plugin's catalog: " +
		"this check is offline.\n"
}

func uncheckedJSON(file string) string {
	return `{"severity": "warning", "file": "` + file + `", "path": "/type", "message": "Not checked: the type.",
		"hint": "Compare it with the plugin's catalog: this check is offline."}`
}

const good = `format: omniview.view/v1
kind: detail
type: acme::v1::Widget
sections:
  - id: state
    kind: facts
    title: State
    rows:
      - {id: cpu, label: CPU, value: /status/cpu, cell: quantity, unit: cores}
      - {id: memory, label: Memory, value: /spec/memory}
`

func TestCheckSaysTheErrorsWithFileLineAndFix(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "views/a.yaml", strings.Replace(good, "label: Memory", "label: a b c d", 1))
	write(t, "views/notes.txt", "not a view")
	write(t, "views/.a.yaml.swp.yaml", "not a view")

	status, out, diagnostics := run("check")
	assert.Equal(t, 1, status)
	assert.Empty(t, diagnostics)
	assert.Equal(t, "views/a.yaml:10: error: /sections/0/rows/1/label: "+
		"A label is at most 3 words. Fix: Shorten the label.\n"+
		unchecked("views/a.yaml")+"failed · 1 view, 1 error, 1 warning\n", out)
}

func TestCheckSaysWhatTheSampleHas(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "views/nodepool.yaml", good)
	write(t, "sample.yaml", "status: {cpu: \"40\"}\n")

	status, out, _ := run("check", "views/", "--object", "sample.yaml")
	assert.Equal(t, 0, status, "a value that is merely absent is no error")
	assert.Equal(t, unchecked("views/nodepool.yaml")+
		"views/nodepool.yaml  /sections/0/rows/0/value  /status/cpu   \"40\"  amount, cores\n"+
		"views/nodepool.yaml  /sections/0/rows/1/value  /spec/memory  nothing there\n"+
		"ok · 1 view, 0 errors, 1 warning\n", out)

	status, out, _ = run("check", "views/nodepool.yaml", "--object=sample.yaml", "--json")
	assert.Equal(t, 0, status)
	var report map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &report))
	assert.JSONEq(t, `{"findings": [`+uncheckedJSON("views/nodepool.yaml")+`], "views": 1, "errors": 0, "warnings": 1,
		"values": [
		{"file": "views/nodepool.yaml", "path": "/sections/0/rows/0/value", "pointer": "/status/cpu",
		 "state": "present", "value": "\"40\"", "note": "amount, cores"},
		{"file": "views/nodepool.yaml", "path": "/sections/0/rows/1/value", "pointer": "/spec/memory", "state": "absent"}
	]}`, out)
}

func TestCheckGivesTheSameFindingsAsJSON(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "a.yaml", good)
	write(t, "b.yaml", good)
	status, out, _ := run("check", "a.yaml", "b.yaml", "a.yaml", "--json")
	assert.Equal(t, 1, status)
	assert.JSONEq(t, `{"views": 2, "errors": 1, "warnings": 2, "findings": [{
		"severity": "error", "file": "b.yaml", "line": 3, "path": "/type",
		"message": "A plugin has one view of a type, and another file has the view of this one.",
		"hint": "Join the sections into a.yaml and remove this file."},
		`+uncheckedJSON("a.yaml")+`, `+uncheckedJSON("b.yaml")+`]}`, out)
}

func TestCheckCountsWhatItLeftOut(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "a.yaml", good+strings.Repeat("      - {id: a}\n", 40))
	status, out, _ := run("check", "a.yaml")
	assert.Equal(t, 1, status)
	assert.Contains(t, out, "error: and ")
	assert.Contains(t, out, "failed · 1 view, 120 errors, 1 warning\n")
}

func TestCheckRefusesWhatItCannotRead(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "views/a.yaml", good)
	require.NoError(t, os.Mkdir("empty", 0o755))
	write(t, "bad-sample.yaml", "a: \"s3cr3t")
	for name, test := range map[string]struct {
		args   []string
		status int
	}{
		"no such folder":  {[]string{"check", "missing"}, 5},
		"no view file":    {[]string{"check", "empty"}, 1},
		"a device":        {[]string{"check", os.DevNull}, 5},
		"no such sample":  {[]string{"check", "--object", "missing"}, 5},
		"not a sample":    {[]string{"check", "--object", "bad-sample.yaml"}, 1},
		"an empty flag":   {[]string{"check", "--object="}, 2},
		"values alone":    {[]string{"check", "--values"}, 2},
		"an unknown flag": {[]string{"check", "--nope"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			status, out, diagnostics := run(test.args...)
			assert.Equal(t, test.status, status)
			assert.NotContains(t, out+diagnostics, "s3cr3t")
		})
	}
}

func TestSchemaIsWritten(t *testing.T) {
	t.Chdir(t.TempDir())
	status, out, _ := run("schema")
	require.Equal(t, 0, status)
	require.True(t, json.Valid([]byte(out)))
	status, quiet, _ := run("schema", "view.schema.json")
	require.Equal(t, 0, status)
	assert.Empty(t, quiet)
	written, err := os.ReadFile("view.schema.json")
	require.NoError(t, err)
	assert.Equal(t, out, string(written))
}

func TestCheckShowsWholeValuesWhenAsked(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "views/a.yaml", good)
	long := strings.Repeat("7", 50)
	write(t, "sample.yaml", "spec: {memory: \""+long+"\"}\n")

	_, out, _ := run("check", "--object", "sample.yaml")
	assert.Contains(t, out, `"`+long[:40]+`"…  text, 50 characters`)
	status, out, _ := run("check", "--object", "sample.yaml", "--values")
	assert.Equal(t, 0, status)
	assert.Contains(t, out, `"`+long+`"  text`)
}

func TestCheckRefusesASampleThatIsNotOfTheType(t *testing.T) {
	t.Chdir(t.TempDir())
	pools := strings.Replace(good, "acme::v1::Widget", "k8s:karpenter.sh/nodepools", 1)
	claims := strings.Replace(good, "acme::v1::Widget", "k8s:karpenter.sh/nodeclaims", 1)
	write(t, "views/pool.yaml", pools)
	write(t, "pool.yaml", "{apiVersion: karpenter.sh/v1, kind: NodePool, status: {cpu: \"1\"}}")
	write(t, "pod.yaml", "{apiVersion: v1, kind: Pod, status: {cpu: \"1\"}}")
	write(t, "other.yaml", "{spec: {other: 1}}")
	write(t, "list.yaml", "{status: [1]}")

	status, out, _ := run("check", "--object", "pool.yaml")
	assert.Equal(t, 0, status, out)
	status, out, _ = run("check", "--object", "pod.yaml")
	assert.Equal(t, 1, status)
	assert.Contains(t, out, "views/pool.yaml: error: /type: The sample's apiVersion and kind are not those")
	status, out, _ = run("check", "--object", "other.yaml")
	assert.Equal(t, 1, status)
	assert.Contains(t, out, "views/pool.yaml: error: The sample has nothing at any path of this view.")

	// Among several views, those of other types are left out.
	write(t, "views/claim.yaml", claims)
	status, out, _ = run("check", "--object", "pool.yaml")
	assert.Equal(t, 0, status, out)
	assert.Contains(t, out, "not compared: views/claim.yaml, the sample is not of its type\n"+
		"ok · 2 views, 0 errors, 1 warning\n")
	assert.NotContains(t, out, "views/claim.yaml  /")
	status, out, _ = run("check", "--object", "pod.yaml")
	assert.Equal(t, 1, status)
	assert.Contains(t, out, "failed · 2 views, 2 errors, 2 warnings")
}

func TestCheckRefusesAnIndexThatTheSampleShows(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "views/a.yaml", strings.Replace(good, "/spec/memory", "/spec/ports/0", 1))
	write(t, "sample.yaml", "{status: {cpu: 1}, spec: {ports: [80]}}")
	status, out, _ := run("check", "--object", "sample.yaml")
	assert.Equal(t, 1, status)
	assert.Contains(t, out, "views/a.yaml: error: /sections/0/rows/1/value: A path has no index")
}

func TestCheckWarnsOfAnUnusualType(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "views/a.yaml", strings.Replace(good, "acme::v1::Widget", "widgets/Widget", 1))
	status, out, _ := run("check")
	assert.Equal(t, 0, status, "a warning fails nothing")
	assert.Equal(t, "views/a.yaml: warning: /type: Not checked: the type, which is not written as namespace:name "+
		"or a plain word. Fix: Write it as the plugin's catalog does.\nok · 1 view, 0 errors, 1 warning\n", out)
}

func TestCheckWarnsOfAViewOfAnotherPluginsType(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "views/a.yaml", "provider: other\n"+good)
	status, out, _ := run("check")
	assert.Equal(t, 0, status, "a warning fails nothing")
	assert.Contains(t, out, "views/a.yaml: warning: /provider: Omniview draws a view only of a plugin's own types, ")
	assert.Contains(t, out, "no plugin.yaml that can be read says")

	write(t, "plugin.yaml", "id: shelf\nversion: 0.1.0\ncapabilities: [views]\nviews: {files: [views/a.yaml]}\n")
	_, out, _ = run("check")
	assert.Contains(t, out, "views/a.yaml: warning: /provider: Omniview draws no view of another plugin's type yet")
	// A view in a folder below views/ is of the same plugin.
	write(t, "views/pools/b.yaml", "provider: shelf\n"+good)
	_, out, _ = run("check", "views/pools")
	assert.NotContains(t, out, "/provider")
	// The folder of the views may be the one that ov runs in.
	t.Chdir("views")
	_, out, _ = run("check", "a.yaml")
	assert.Contains(t, out, "another plugin's type")

	write(t, "a.yaml", "provider: shelf\n"+good)
	_, out, _ = run("check", "a.yaml")
	assert.NotContains(t, out, "/provider")
}
