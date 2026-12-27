//go:build unix

package plugincheck_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

// The types that the fixtures ask of the Kubernetes plugin.
const (
	nodes      = "k8s:/nodes"
	pools      = "k8s:karpenter.sh/nodepools"
	claims     = "k8s:karpenter.sh/nodeclaims"
	everyKarp  = "k8s:karpenter.sh/*"
	nodePool   = "karpenter.sh/nodepool"
	kubernetes = "kubernetes"
)

const requiring = `requires:
  connections:
    - plugin: kubernetes
      operations: [catalog, get, update]
      resource_types: ["k8s:/nodes", "k8s:karpenter.sh/nodeclaims", "k8s:karpenter.sh/nodepools"]
      optional: true
`

type obj = map[string]any

func types(patterns ...string) obj {
	out := []obj{}
	for _, pattern := range patterns {
		out = append(out, obj{"provider": kubernetes, "type": pattern})
	}
	return obj{"type": out}
}

// offered is one offer of extensions.v2.json and its binding.
type offered struct {
	id, kind, label, target string
	when                    []obj
	more                    obj
}

func tab(id, label string, when ...obj) offered {
	return offered{id: id, kind: "view", label: label, target: "host/resource-tab", when: when}
}

func item(id string, action obj) offered {
	return offered{
		id: id, kind: "menu", label: id, target: "host/resource-item", when: []obj{types(claims)},
		more: obj{"action": action},
	}
}

func extensions(t *testing.T, offers ...offered) string {
	t.Helper()
	declared, bound := []obj{}, []obj{}
	for _, o := range offers {
		one := obj{"id": o.id, "kind": o.kind, "label": o.label, "protocol": "x@1", "requests": []string{}}
		for key, value := range o.more {
			one[key] = value
		}
		declared = append(declared, one)
		binding := obj{"offer": o.id, "target": o.target}
		if len(o.when) > 0 {
			binding["when"] = o.when
		}
		bound = append(bound, binding)
	}
	data, err := json.Marshal(obj{
		"schemaVersion": 2, "id": "notes", "points": []obj{}, "offers": declared, "bindings": bound,
	})
	require.NoError(t, err)
	return string(data)
}

// authored is a plugin that requires the types, with a UI whose build writes the offers, and source that names what
// they name.
func authored(t *testing.T, source string, offers ...offered) map[string]string {
	t.Helper()
	plugin := uiFiles(files(), `"build": "x", "test": "x", "typecheck": "x"`)
	plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, ui]", 1) + requiring
	plugin["ui/src/extension.ts"] = source
	plugin["ui/offers.json"] = extensions(t, offers...)
	return plugin
}

// builds is a pnpm whose build writes what a UI build writes: the offers, copied with their own time, and the facts
// that list each file with its digest.
func builds(t *testing.T) {
	t.Helper()
	listing(t, `$({ sha256sum offers.json 2>/dev/null || shasum -a 256 offers.json; } | cut -d" " -f1)`)
}

// listing is builds with what the facts say the digest of the offers is.
func listing(t *testing.T, digest string) {
	t.Helper()
	fake(t, "pnpm", `if [ "$*" = "run build" ]; then mkdir -p dist/assets
	files=
	if [ -f offers.json ]; then cp -p offers.json dist/assets/extensions.v2.json
		files="{\"path\":\"assets/extensions.v2.json\",\"sha256\":\"`+digest+`\"}"
	fi
	rest="\"built\":{},\"files\":[$files],\"uses\":[]"
	echo "{\"format\":\"omniview.ui-facts/v1\",\"pluginId\":\"notes\",$rest}" > dist/ui-facts.json
fi
exit 0`)
}

// silent are the findings of the rules of what says nothing, one line each.
func silent(report plugincheck.Report) []string {
	out := []string{}
	for _, f := range report.Findings {
		for _, rule := range []string{"types.", "action.", "offers.", "check."} {
			if strings.HasPrefix(f.Rule, rule) {
				at := f.File
				if f.Line > 0 {
					at += ":" + strconv.Itoa(f.Line)
				}
				out = append(out, fmt.Sprintf("%s: %s %s: %s", at, f.Severity, f.Rule, f.Message))
			}
		}
	}
	return out
}

func looked(t *testing.T, plugin map[string]string) plugincheck.Report {
	t.Helper()
	builds(t)
	report := check(t, plugincheck.Options{Dir: write(t, plugin)})
	require.NotEqual(t, plugincheck.StateNotRun, stage(t, report, plugincheck.StageUI).State, report.Stages)
	return report
}

// askedAt is the line of the manifest of the plugin that holds text.
func askedAt(t *testing.T, plugin map[string]string, text string) int {
	t.Helper()
	before, _, found := strings.Cut(plugin["plugin.yaml"], text)
	require.True(t, found, "plugin.yaml holds no %q", text)
	return strings.Count(before, "\n") + 1
}

func TestATypeOneLetterFromOneThatIsAskedForIsNamed(t *testing.T) {
	plugin := authored(t, "export {}\n")
	plugin["plugin.yaml"] += "visuals:\n  packs: [visuals/types.json]\n"
	plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], "[agent, ui]", "[agent, ui, visuals]", 1)
	plugin["visuals/types.json"] = `{
  "schema": "omniview.visuals/v1",
  "id": "notes/types",
  "types": [
    {"target": {"provider": "kubernetes", "type": "k8s:karpenter.sh/nodepool"}, "style": {"icon": "layers"}},
    {"target": {"provider": "kubernetes", "type": "k8s:karpenter.sh/nodeoverlays"}, "style": {"icon": "layers"}}
  ]
}
`
	report := looked(t, plugin)
	require.Equal(t, []string{fmt.Sprintf(`visuals/types.json:5: warning types.near: `+
		`"k8s:karpenter.sh/nodepool" is one letter away from "k8s:karpenter.sh/nodepools" in plugin.yaml:%d.`,
		askedAt(t, plugin, pools))}, silent(report), report.Findings)
	i := slices.IndexFunc(report.Findings, func(f contract.Finding) bool { return f.Rule == "types.near" })
	require.Equal(t, "If both mean the same, write them the same.", report.Findings[i].Hint)
	require.Equal(t, plugincheck.StageManifest, report.Findings[i].Stage)
	// A type that the owner lends in one of its grants is a type of its own, not a slip.
	owner := write(t, map[string]string{"plugin.yaml": "id: kubernetes\nexports:\n  connections:\n" +
		"    grants:\n      - {operations: [get], resource_types: [\"k8s:karpenter.sh/nodepool\"]}\n"})
	report = check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true, Owners: []string{owner}})
	require.NotContains(t, strings.Join(silent(report), "\n"), "types.near")
}

func TestAGroupAPluginAndALabelOneLetterOffAreNamed(t *testing.T) {
	cases := map[string]struct {
		source string
		offers []offered
		want   func(plugin map[string]string) string
	}{
		"a group": {
			"const all = 'k8s:karpeter.sh/*';\n",
			[]offered{tab("about", "Karpenter", types("k8s:karpeter.sh/*"))},
			func(plugin map[string]string) string {
				return fmt.Sprintf(`ui/src/extension.ts:1: warning types.near: The group "k8s:karpeter.sh/" is one letter `+
					`away from "k8s:karpenter.sh/" in plugin.yaml:%d.`, askedAt(t, plugin, "karpenter.sh/"))
			},
		},
		"a plugin": {
			"\nconst from = { of: 'kubernets', kinds: ['k8s:/nodes'] };\n",
			[]offered{{
				id: "node", kind: "view", label: "Node", target: "host/resource-tab", when: []obj{types(nodes)},
				more: obj{"linked": obj{"of": "kubernets", "kinds": []string{nodes}}},
			}},
			func(plugin map[string]string) string {
				return fmt.Sprintf(`ui/src/extension.ts:2: warning types.near: The plugin "kubernets" is one letter away `+
					`from "kubernetes" in plugin.yaml:%d.`, askedAt(t, plugin, "plugin: kubernetes"))
			},
		},
		"a label": {
			"const made = { label: 'karpenter.sh/node-pool' };\nconst column = { label: 'karpenter.sh/nodepool' };\n" +
				"const also = 'karpenter.sh/nodepool';\n",
			[]offered{
				tab("made", "Made", types(nodes), obj{"label": "karpenter.sh/node-pool"}),
				tab("one", "One", types(nodes), obj{"label": nodePool}),
				{
					id: "col", kind: "cell", label: "NodePool", target: "host/list-column", when: []obj{types(nodes)},
					more: obj{"value": obj{"label": nodePool}},
				},
			},
			func(map[string]string) string {
				return `ui/src/extension.ts:1: warning types.near: The label "karpenter.sh/node-pool" is one letter away ` +
					`from "karpenter.sh/nodepool" in ui/src/extension.ts:2.`
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plugin := authored(t, tc.source, tc.offers...)
			report := looked(t, plugin)
			require.Equal(t, []string{tc.want(plugin)}, silent(report), report.Findings)
			require.Empty(t, report.NotCompared)
		})
	}
}

// A label that stands once in the offers is compared with what the backend names.
func TestALabelOneLetterFromWhatTheBackendReadsIsNamed(t *testing.T) {
	plugin := authored(t, "const made = { label: 'karpenter.sh/node-pool' };\n",
		tab("made", "Made", types(nodes), obj{"label": "karpenter.sh/node-pool"}))
	plugin = goFiles(plugin, "package main\n\nimport _ \"encoding/json\"\n\nconst pool = \"karpenter.sh/nodepool\"\n\n"+
		"func main() { _ = pool }\n")
	report := looked(t, plugin)
	require.Equal(t, []string{`ui/src/extension.ts:1: warning types.near: The label "karpenter.sh/node-pool" is one ` +
		`letter away from "karpenter.sh/nodepool" in pkg/main.go:5.`}, silent(report), report.Findings)
}

// The key that the backend reads is the right one, however many offers write the other.
func TestTheLabelThatTheBackendReadsIsTheRightOne(t *testing.T) {
	const typo = "karpenter.sh/node-pool"
	source := "const made = { label: '" + typo + "' };\nconst column = { label: '" + nodePool + "' };\n"
	plugin := authored(t, source,
		tab("a", "A", types(nodes), obj{"label": typo}), tab("b", "B", types(nodes), obj{"label": typo}),
		tab("c", "C", types(nodes), obj{"label": typo}), tab("d", "D", types(nodes), obj{"label": nodePool}))
	plugin = goFiles(plugin, "package main\n\nconst pool = \"karpenter.sh/nodepool\"\n\nfunc main() { _ = pool }\n")
	report := looked(t, plugin)
	require.Equal(t, []string{`ui/src/extension.ts:1: warning types.near: The label "karpenter.sh/node-pool" is one ` +
		`letter away from "karpenter.sh/nodepool" in ui/src/extension.ts:2.`}, silent(report), report.Findings)
}

// linking makes the plugin's backend of an SDK module, one that can describe a binary or one from before that, and of
// the main given: pack runs no other.
func linking(t *testing.T, plugin map[string]string, describes bool, body string, imports ...string) map[string]string {
	t.Helper()
	index, err := os.ReadFile("../contract/index.json")
	require.NoError(t, err)
	plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], "[agent, ui]", "[agent, ui, resource]", 1)
	quoted := []string{}
	for _, name := range append(imports, "os") {
		quoted = append(quoted, "\t"+strconv.Quote(name)+"\n")
	}
	slices.Sort(quoted)
	// The index is in the binary of a plugin, which is how pack knows it for the one of the source's SDK.
	plugin = goFiles(plugin, "package main\n\nimport (\n"+strings.Join(slices.Compact(quoted), "")+
		"\n\t\"github.com/omniviewdev/plugin-sdk/pkg/contract\"\n)\n\nfunc main() {\n"+
		"\tif len(os.Args) > 100 {\n\t\tos.Stdout.WriteString(contract.Index)\n\t}\n"+body+"}\n")
	plugin["go.mod"] += "\nrequire github.com/omniviewdev/plugin-sdk v0.99.0\n" +
		"\nreplace github.com/omniviewdev/plugin-sdk => ./sdk\n"
	plugin["sdk/go.mod"] = "module github.com/omniviewdev/plugin-sdk\n\ngo 1.26\n"
	plugin["sdk/pkg/contract/index.go"] = "package contract\n\nimport _ \"embed\"\n\n" +
		"//go:embed index.json\nvar Index string\n"
	plugin["sdk/pkg/contract/index.json"] = string(index)
	if describes {
		plugin["sdk/schema/contract/describe/v1.json"] = "{}\n"
	}
	return plugin
}

// backend is a plugin whose binary describes the actions of its connections, or, from an SDK before that, none.
func backend(t *testing.T, plugin map[string]string, lists bool) map[string]string {
	t.Helper()
	document := `{"format":"omniview.plugin-describe/v1","id":"notes","capabilities":["resource"],` +
		`"traits":{"resource":[]}}`
	with := strings.TrimSuffix(document, "}") + `,"actions":[` +
		`{"id":"node-do-not-disrupt-on","params":["name","uid","count"],"text":["name","uid"],"required":["name","uid"]},` +
		`{"id":"node-do-not-disrupt-off","params":[],"text":[],"required":[]}]}`
	asked := ""
	if lists {
		asked = "\tif os.Getenv(\"OMNIVIEW_DESCRIBE_ACTIONS\") == \"1\" {\n\t\tfmt.Println(`" + with + "`)\n\t\treturn\n\t}\n"
	}
	return linking(t, plugin, true, asked+"\tfmt.Println(`"+document+"`)\n", "fmt")
}

// describing is a plugin whose binary describes itself with the given id and members, whoever asks.
func describing(t *testing.T, plugin map[string]string, id, members string) map[string]string {
	t.Helper()
	document := `{"format":"omniview.plugin-describe/v1","id":"` + id + `","capabilities":["resource"],` +
		`"traits":{"resource":[]},` + members + `}`
	return linking(t, plugin, true, "\tfmt.Println(`"+document+"`)\n", "fmt")
}

// A binary of an SDK from before describe mode would start as a plugin: a check never runs it.
func TestABinaryThatCannotDescribeIsNotRun(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	fills := obj{"kind": "action", "id": "gone", "fill": obj{"name": "id"}}
	plugin := linking(t, authored(t, "export {}\n", item("on", fills)), false,
		"\t_ = os.WriteFile("+strconv.Quote(ran)+", nil, 0o600)\n")
	report := looked(t, plugin)
	require.NoFileExists(t, ran)
	require.Empty(t, silent(report), report.Findings)
	require.Equal(t, []string{"actions (the plugin's SDK does not list them; v0.82.0 or newer does)"},
		report.NotCompared)
}

// The work of comparing is the square of what a plugin writes: it has a bound, and past it what is left is said to be
// not compared.
func TestComparingIsBounded(t *testing.T) {
	cases := map[string]struct {
		offer func(i int) offered
		want  string
	}{
		"offers of one name": {
			func(i int) offered { return tab(fmt.Sprintf("t%d", i), "Capacity") },
			"offers of one name (too many to compare)",
		},
		"names one letter apart": {
			func(i int) offered {
				return tab(fmt.Sprintf("t%d", i), fmt.Sprintf("L%d", i), obj{"label": fmt.Sprintf("x.example.com/key%04d", i)})
			},
			"names one letter apart (too many to report)",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			offers := make([]offered, 1500)
			for i := range offers {
				offers[i] = tc.offer(i)
			}
			plugin := authored(t, "export {}\n", offers...)
			builds(t)
			dir := write(t, plugin)
			start := time.Now()
			report := check(t, plugincheck.Options{Dir: dir})
			require.Less(t, time.Since(start), 10*time.Second)
			require.Contains(t, report.NotCompared, tc.want)
			require.NotEqual(t, contract.VerifyPass, report.Verdict)
		})
	}
}

// Nor does the list of what was not compared grow with the plugin.
func TestWhatWasNotComparedIsAShortList(t *testing.T) {
	offers := make([]offered, 200)
	for i := range offers {
		offers[i] = item(fmt.Sprintf("item%d", i), obj{"kind": "action", "id": fmt.Sprintf("other%d", i)})
	}
	report := looked(t, backend(t, authored(t, "export {}\n", offers...), true))
	require.Len(t, report.NotCompared, 21)
	require.Equal(t, "more that is not listed", report.NotCompared[20])
}

func TestOffersThatCannotStandTogetherMayShareAName(t *testing.T) {
	field := func(name, value string) obj { return obj{"field": name, "equals": value} }
	label := func(value string) obj { return obj{"label": "tier", "equals": value} }
	serves := func(provider string) obj { return obj{"serves": []obj{{"provider": provider, "type": "*"}}} }
	at := func(id, target string, when ...obj) offered {
		return offered{id: id, kind: "view", label: "Capacity", target: target, when: when}
	}
	const tabs, panels, connections = "host/resource-tab@1", "host/resource-panel@1", "host/connection-panel@1"
	apart := map[string][2]offered{
		"two points": {
			at("a", panels, types(pools)), at("b", connections, field("plugin", kubernetes)),
		},
		"two versions": {
			at("a", tabs, types(pools), field("version", "v1")), at("b", tabs, types(pools), field("version", "v2")),
		},
		"two values of a label": {
			at("a", tabs, types(pools), label("dev")), at("b", tabs, types(pools), label("prod")),
		},
		"two plugins' connections": {
			at("a", connections, field("plugin", "aws")), at("b", connections, field("plugin", kubernetes)),
		},
		"what two connections serve":       {at("a", connections, serves("aws")), at("b", connections, serves(kubernetes))},
		"a provider and a type of another": {at("a", tabs, field("provider", "aws")), at("b", tabs, types(pools))},
		"a type and a test of another":     {at("a", tabs, field("type", nodes)), at("b", tabs, types(pools))},
	}
	for name, pair := range apart {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, silent(looked(t, authored(t, "export {}\n", pair[0], pair[1]))))
		})
	}
	together := map[string][2]offered{
		"one value of a label": {at("a", tabs, types(pools), label("dev")), at("b", tabs, types(pools), label("dev"))},
		"two labels": {
			at("a", tabs, types(pools), label("dev")), at("b", tabs, types(pools), obj{"label": "zone", "equals": "a"}),
		},
		"one plugin's connections": {
			at("a", connections, field("plugin", kubernetes)), at("b", connections, serves(kubernetes)),
		},
		"two links": {
			at("a", tabs, obj{"linked": nodes, "of": kubernetes}), at("b", tabs, obj{"linked": claims, "of": kubernetes}),
		},
	}
	for name, pair := range together {
		t.Run(name, func(t *testing.T) {
			report := looked(t, authored(t, "export {}\n", pair[0], pair[1]))
			require.Len(t, silent(report), 1, report.Findings)
			require.Contains(t, silent(report)[0], "offers.same-label")
		})
	}
}

// A condition names a type and a plugin as an offer's link does.
func TestALinkThatAConditionNamesIsCompared(t *testing.T) {
	plugin := authored(t, "const link = { linked: 'k8s:/node' };\n",
		tab("a", "A", obj{"linked": "k8s:/node", "of": kubernetes}))
	require.Equal(t, []string{fmt.Sprintf(`ui/src/extension.ts:1: warning types.near: "k8s:/node" is one letter away `+
		`from "k8s:/nodes" in plugin.yaml:%d.`, askedAt(t, plugin, nodes))}, silent(looked(t, plugin)))

	plugin = authored(t, "const link = { of: 'kubernets' };\n", tab("a", "A", obj{"linked": nodes, "of": "kubernets"}))
	require.Equal(t, []string{fmt.Sprintf(`ui/src/extension.ts:1: warning types.near: The plugin "kubernets" is one `+
		`letter away from "kubernetes" in plugin.yaml:%d.`, askedAt(t, plugin, "plugin: kubernetes"))},
		silent(looked(t, plugin)))
}

// A name that the SDK takes does not make the list of actions unreadable.
func TestAnyNameOfAParameterIsRead(t *testing.T) {
	fills := obj{"kind": "action", "id": "drainx", "fill": obj{"name": "id"}}
	plugin := describing(t, authored(t, "export {}\n", item("on", fills)), "notes",
		`"actions":[{"id":"drain","params":["durée","name"],"text":["name"],"required":[]}]`)
	report := looked(t, plugin)
	require.Empty(t, report.NotCompared)
	require.Len(t, silent(report), 1, report.Findings)
	require.Contains(t, silent(report)[0], "error action.unknown")
}

// What cannot be known of the actions is said, and nothing is judged by it.
func TestActionsThatCannotBeKnownJudgeNothing(t *testing.T) {
	const unusable = "actions (the backend's description of itself cannot be used)"
	drain := func(params, text string) string {
		return `"actions":[{"id":"drain","params":` + params + `,"text":` + text + `,"required":[]}]`
	}
	cases := map[string]struct{ id, members, want string }{
		"another plugin":            {"other", drain(`["name"]`, `["name"]`), unusable},
		"a parameter twice":         {"notes", drain(`["name","name"]`, `["name"]`), unusable},
		"text that is no parameter": {"notes", drain(`["uid"]`, `["name"]`), unusable},
		"a list it could not write": {
			"notes", `"actionsUnlisted":true`,
			"actions (the backend did not provide a list)",
		},
	}
	fills := obj{"kind": "action", "id": "drain", "fill": obj{"name": "id"}}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			report := looked(t, describing(t, authored(t, "export {}\n", item("on", fills)), tc.id, tc.members))
			require.Empty(t, silent(report), report.Findings)
			require.Equal(t, []string{tc.want}, report.NotCompared)
		})
	}
}

// What only the person can type is left to the form.
func TestARequiredParameterThatCannotBeFilledIsNotAskedFor(t *testing.T) {
	fills := obj{"kind": "action", "id": "drain", "fill": obj{"name": "id"}}
	report := looked(t, describing(t, authored(t, "export {}\n", item("on", fills)), "notes",
		`"actions":[{"id":"drain","params":["name","seconds"],"text":["name"],"required":["name","seconds"]}]`))
	require.Empty(t, silent(report), report.Findings)
}

// Short label keys are words of their own, and a key that the Go code reads is one.
func TestShortLabelKeysAndThoseThatTheBackendReadsAreNotTypos(t *testing.T) {
	columns := func(keys ...string) []offered {
		var out []offered
		for i, key := range keys {
			out = append(out, offered{
				id: fmt.Sprintf("c%d", i), kind: "cell", label: fmt.Sprintf("C%d", i), target: "host/list-column",
				when: []obj{types(nodes)}, more: obj{"value": obj{"label": key}},
			})
		}
		return out
	}
	require.Empty(t, silent(looked(t, authored(t, "export {}\n", columns("cpu", "gpu")...))))

	plugin := authored(t, "export {}\n", columns("team-a", "team-b", "owner", "owners", "stage", "stager")...)
	plugin = goFiles(plugin, `package main

type object struct{ Labels map[string]string }

func (object) GetLabels() map[string]string { return nil }

func nested(m map[string]any, fields ...string) {}

func main() {
	var o object
	_, _ = o.Labels["team-a"], o.GetLabels()["team-b"]
	nested(nil, "metadata", "labels", "owner")
	nested(nil, "metadata", "labels", "owners")
	var labels interface{ Get(string) string }
	_, _ = labels.Get("stage"), labels.Get("stager")
}
`)
	require.Empty(t, silent(looked(t, plugin)))
}

// What the owner that the run is given exports by name is there.
func TestNamesThatTheOwnerExportsAreNotTypos(t *testing.T) {
	const widget, widgets = "k8s:acme.io/widget", "k8s:acme.io/widgets"
	owner := write(t, map[string]string{"plugin.yaml": "id: kubernetes\nexports:\n  connections:\n" +
		"    operations: [get]\n    resource_types: [\"" + widget + "\", \"" + widgets + "\", " +
		"\"k8s:x.sh/v1/*\", \"k8s:x.sh/v2/*\"]\n"})
	run := func(offers ...offered) plugincheck.Report {
		plugin := authored(t, "export {}\n", offers...)
		plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], `["k8s:/nodes", `,
			`["k8s:acme.io/*", "k8s:x.sh/*", "k8s:/nodes", `, 1)
		builds(t)
		return check(t, plugincheck.Options{Dir: write(t, plugin), Owners: []string{owner}})
	}
	both := []offered{
		tab("a", "A", types(widget)), tab("b", "B", types(widgets)),
		tab("c", "C", types("k8s:x.sh/v1/*")), tab("d", "D", types("k8s:x.sh/v2/*")),
	}
	require.Empty(t, silent(run(both...)))

	said := silent(run(tab("a", "A", types("k8s:acme.io/widgts"))))
	require.Len(t, said, 1)
	require.Contains(t, said[0], `"k8s:acme.io/widgts" is one letter away from "`+widgets+`"`)
}

func TestAnItemThatFillsWhatTheBackendDoesNotTake(t *testing.T) {
	const source = "const chosen = { name: 'id', uid: 'incarnation' };\n" +
		"const nodeOn = { action: { kind: 'action', id: 'node-do-not-disrupted-on', fill: chosen } };\n"
	run := func(id string, fill obj) obj { return obj{"kind": "action", "id": id, "fill": fill} }
	const on = "node-do-not-disrupt-on"
	cases := map[string]struct {
		action obj
		want   []string
		line   int
	}{
		"an action it does not have": {
			run("node-do-not-disrupted-on", obj{"name": "id", "uid": "incarnation"}),
			[]string{`error action.unknown: The item "nodeOn" runs "node-do-not-disrupted-on", which the backend does ` +
				`not have. It has node-do-not-disrupt-on, node-do-not-disrupt-off.`}, 2,
		},
		"a parameter it does not take, and one left out": {
			run(on, obj{"nam": "id", "uid": "incarnation"}),
			[]string{
				`error action.parameter: The item "nodeOn" fills "nam", which "` + on + `" does not take. It takes name, ` +
					`uid, count.`,
				`warning action.parameter: The item "nodeOn" does not fill "name", which "` + on + `" requires.`,
			}, 0,
		},
		"a parameter that is no text": {
			run(on, obj{"name": "id", "uid": "incarnation", "count": "id"}),
			[]string{`error action.parameter: The item "nodeOn" fills "count" of "` + on + `", which is not text, so ` +
				`the item is never offered.`}, 0,
		},
		"all it takes": {run(on, obj{"name": "id", "uid": "incarnation"}), []string{}, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plugin := backend(t, authored(t, source, item("nodeOn", tc.action)), true)
			report := looked(t, plugin)
			got := silent(report)
			for i := range got {
				_, got[i], _ = strings.Cut(got[i], ": ")
			}
			require.Equal(t, tc.want, got, report.Findings)
			require.Empty(t, report.NotCompared)
			// What to do is said of the mistake, not of the rule.
			for _, f := range report.Findings {
				switch {
				case strings.Contains(f.Message, "does not take"), strings.Contains(f.Message, "is not text"):
					require.Equal(t, "Fill a parameter that the action declares as text.", f.Hint)
				case strings.Contains(f.Message, "does not fill"):
					require.Equal(t, "Fill every parameter that the action requires and that no person types.", f.Hint)
				case f.Rule == "action.unknown":
					require.Equal(t, "Name an action that the backend declares.", f.Hint)
				}
			}
			if tc.line > 0 {
				require.Equal(t, "ui/src/extension.ts", report.Findings[0].File)
				require.Equal(t, tc.line, report.Findings[0].Line)
			}
			want := plugincheck.StatePassed
			if len(tc.want) > 0 && strings.HasPrefix(tc.want[0], "error") {
				want = plugincheck.StateFailed
			}
			require.Equal(t, want, stage(t, report, plugincheck.StageUI).State)
		})
	}
}

func TestWhatCouldNotBeLookedAtIsSaid(t *testing.T) {
	fills := obj{"kind": "action", "id": "gone", "fill": obj{"name": "id"}}
	mine := obj{"kind": "action", "id": "restart"}

	// An SDK from before it listed its actions.
	report := looked(t, backend(t, authored(t, "export {}\n", item("on", fills), item("restartItem", mine)), false))
	require.Empty(t, silent(report), report.Findings)
	require.Equal(t, []string{"actions (the plugin's SDK does not list them; v0.82.0 or newer does)"},
		report.NotCompared)

	// An item that fills nothing may run an action of the plugin of the page.
	report = looked(t, backend(t, authored(t, "export {}\n", item("restartItem", mine)), true))
	require.Empty(t, silent(report), report.Findings)
	require.Equal(t, []string{`action "restart" of "restartItem" (it may belong to the plugin of the page)`},
		report.NotCompared)

	plugin := authored(t, "export {}\n")
	report = check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Equal(t, []string{"offers (--quick builds no UI)"}, report.NotCompared)

	fake(t, "pnpm", `[ "$*" = "run build" ] && exit 1; exit 0`)
	report = check(t, plugincheck.Options{Dir: write(t, plugin)})
	require.Equal(t, []string{"offers (the UI did not build)"}, report.NotCompared)

	// A plugin with nothing of this says nothing of it.
	report = check(t, plugincheck.Options{Dir: write(t, files()), Quick: true})
	require.Empty(t, report.NotCompared)
}

func TestOffersOfAnEarlierBuildAreNotRead(t *testing.T) {
	plugin := authored(t, "export {}\n")
	delete(plugin, "ui/offers.json")
	plugin["ui/dist/assets/extensions.v2.json"] = extensions(t, tab("about", "Karpenter", types("k8s:karpeter.sh/*")))
	dir := write(t, plugin)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "ui/dist/assets/extensions.v2.json"), old, old))
	builds(t)
	report := check(t, plugincheck.Options{Dir: dir})
	require.Empty(t, silent(report), report.Findings)
}

// What the facts of this build list is of this build, however old the file itself says it is.
func TestOffersThatTheFactsListAreReadWhateverTheirTime(t *testing.T) {
	plugin := authored(t, "export {}\n", tab("about", "Karpenter", types("k8s:/node")))
	builds(t)
	dir := write(t, plugin)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "ui/offers.json"), old, old))
	report := check(t, plugincheck.Options{Dir: dir})
	require.Len(t, silent(report), 1, report.Findings)
	require.Empty(t, report.NotCompared)
}

// Offers that are listed and are not the file listed are not compared, which is said.
func TestOffersThatAreNotTheListedFileAreNotCompared(t *testing.T) {
	plugin := authored(t, "export {}\n", tab("about", "Karpenter", types("k8s:/node")))
	listing(t, strings.Repeat("0", 64))
	report := check(t, plugincheck.Options{Dir: write(t, plugin)})
	require.Empty(t, silent(report), report.Findings)
	require.Equal(t, []string{"offers (ui/dist/assets/extensions.v2.json is not the file that the build listed)"},
		report.NotCompared)
	require.NotEqual(t, contract.VerifyPass, report.Verdict)
}

// A long key without a domain is compared with what the Go code looks up.
func TestAShortKeyIsNotAndALongOneIsComparedWithWhatTheBackendReads(t *testing.T) {
	plugin := authored(t, "const made = { label: 'regoin' };\n",
		tab("made", "Made", types(nodes), obj{"label": "regoin"}), tab("zone", "Zone", types(nodes), obj{"label": "zome"}))
	plugin = goFiles(plugin, `package main

var labels map[string]string

func main() { _, _ = labels["region"], labels["zone"] }
`)
	report := looked(t, plugin)
	require.Equal(t, []string{`ui/src/extension.ts:1: warning types.near: The label "regoin" is one letter away from ` +
		`"region" in pkg/main.go:5.`}, silent(report), report.Findings)
}

func TestTwoOffersWithOneNameOnOnePage(t *testing.T) {
	both := func(first, second obj) []offered {
		return []offered{tab("capacity", "Karpenter", first), tab("claims", "Karpenter", second)}
	}
	const source = "const capacity = 1;\nconst claims = 2;\n"
	report := looked(t, authored(t, source, both(types(everyKarp), types(pools))...))
	require.Equal(t, []string{`ui/src/extension.ts:2: warning offers.same-label: The tabs "capacity" and "claims" are ` +
		`both called "Karpenter" and can stand on one page.`}, silent(report), report.Findings)

	require.Empty(t, silent(looked(t, authored(t, source, both(types(pools), types(claims))...))))
	// A menu item and a tab of one name stand in two places.
	other := authored(t, source, tab("capacity", "Karpenter", types(pools)), offered{
		id: "claims", kind: "menu", label: "Karpenter", target: "host/resource-item", when: []obj{types(pools)},
	})
	require.Empty(t, silent(looked(t, other)))
}

func TestACheckOfAnotherPluginsTypeThatIsNotAskedForNeverRuns(t *testing.T) {
	plugin := files()
	plugin["plugin.yaml"] += requiring + "checks:\n  packs: [checks/nodepools.yaml]\n"
	// A plugin of only data requires no connection: this one has a backend too.
	plugin = goFiles(plugin, goMain)
	plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], "[agent]", "[agent, resource, checks]", 1)
	plugin["checks/nodepools.yaml"] = `schema: omniview.checks/v1
checks:
  - id: notes/nodepool.not-ready
    version: 1.0.0
    title: NodePool not ready
    category: reliability
    severity: warning
    maturity: stable
    target:
      provider: kubernetes
      type: k8s:karpenter.sh/nodepools
    when: "false"
`
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Equal(t, []string{`checks/nodepools.yaml:3: warning check.not-run: "notes/nodepool.not-ready" checks a ` +
		`type of kubernetes that requires.connections does not ask to enumerate, so it never runs.`},
		silent(report), report.Findings)

	// With nothing asked of the other plugin it never runs either.
	asked := plugin["plugin.yaml"]
	plugin["plugin.yaml"] = strings.Replace(asked, requiring, "", 1)
	require.Len(t, silent(check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})), 1)
	plugin["plugin.yaml"] = asked

	// Once the type is asked for to be enumerated, Omniview may run it.
	plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], "[catalog, get, update]", "[catalog, enumerate]", 1)
	require.Empty(t, silent(check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})))

	// A pattern that is asked holds the types beneath it and not its bare prefix. A target of many types runs on those
	// that are asked.
	plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], `"k8s:karpenter.sh/nodepools"`, `"k8s:acme.io/*"`, 1)
	warned := func(target string) []string {
		pack := plugin["checks/nodepools.yaml"]
		defer func() { plugin["checks/nodepools.yaml"] = pack }()
		plugin["checks/nodepools.yaml"] = strings.Replace(pack, "k8s:karpenter.sh/nodepools", target, 1)
		return silent(check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true}))
	}
	require.Empty(t, warned("k8s:acme.io/things"))
	require.Empty(t, warned(`"k8s:acme.io/*"`))
	require.Len(t, warned("k8s:acme.io/"), 1)

	// A target without a provider is the pack's fault, and said as that alone.
	unnamed := strings.Replace(plugin["checks/nodepools.yaml"], "      provider: kubernetes\n", "", 1)
	plugin["checks/nodepools.yaml"] = unnamed
	report = check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Empty(t, silent(report), report.Findings)
	require.NotEmpty(t, report.Findings)
}

func TestWhatIsNotOneMistakeOfTheSameThingIsNotNamed(t *testing.T) {
	// Two letters apart, and two near types that are both asked for.
	plugin := authored(t, "export {}\n", tab("a", "A", types(nodes)), tab("b", "B", types("k8s:/pods")))
	plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], `"k8s:/nodes", `, `"k8s:/nodes", "k8s:/node", `, 1)
	require.Empty(t, silent(looked(t, plugin)))
}

func TestAHostileNameIsOneCleanLine(t *testing.T) {
	long := "k8s:x.sh/" + strings.Repeat("a", 10_000)
	plugin := authored(t, "export {}\n",
		tab("a", "A", types(long)), tab("b", "B", types(long+"b")),
		tab("c", "C", types("k8s:karpenter.sh/node\x1b[31m\npool")),
		tab("d", "D", types("k8s:karpenter.sh/nodepoo\x1b[31m\nl")))
	report := looked(t, plugin)
	for _, line := range silent(report) {
		require.NotContains(t, line, "\x1b")
		require.NotContains(t, line, "\n")
		require.Less(t, len(line), 700)
	}
}

func TestThousandsOfTypesAreComparedAtOnce(t *testing.T) {
	offers := []offered{}
	var patterns []string
	for i := range 4000 {
		patterns = append(patterns, fmt.Sprintf("k8s:group%d.example.com/kind%dthings", i%40, i*7919))
		if len(patterns) == 16 {
			offers = append(offers, tab(fmt.Sprintf("t%d", i), fmt.Sprintf("L%d", i), types(patterns...)))
			patterns = nil
		}
	}
	plugin := authored(t, "export {}\n", offers...)
	builds(t)
	dir := write(t, plugin)
	start := time.Now()
	check(t, plugincheck.Options{Dir: dir})
	require.Less(t, time.Since(start), 5*time.Second)
}
