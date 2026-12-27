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

// builds is a pnpm whose build writes what a UI build writes.
func builds(t *testing.T) {
	t.Helper()
	fake(t, "pnpm", `if [ "$*" = "run build" ]; then mkdir -p dist/assets && echo '{}' > dist/ui-facts.json
	[ -f offers.json ] && cp offers.json dist/assets/extensions.v2.json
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

// lineIn is the line of the file of the plugin that holds text.
func lineIn(t *testing.T, plugin map[string]string, file, text string) int {
	t.Helper()
	before, _, found := strings.Cut(plugin[file], text)
	require.True(t, found, "%s holds no %q", file, text)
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
		lineIn(t, plugin, "plugin.yaml", pools))}, silent(report), report.Findings)
	i := slices.IndexFunc(report.Findings, func(f contract.Finding) bool { return f.Rule == "types.near" })
	require.Equal(t, "If both mean the same, write them the same.", report.Findings[i].Hint)
	require.Equal(t, plugincheck.StageManifest, report.Findings[i].Stage)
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
					`away from "k8s:karpenter.sh/" in plugin.yaml:%d.`, lineIn(t, plugin, "plugin.yaml", "karpenter.sh/"))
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
					`from "kubernetes" in plugin.yaml:%d.`, lineIn(t, plugin, "plugin.yaml", "plugin: kubernetes"))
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

// backend is a plugin whose binary describes the actions of its connections, or, from an SDK before that, none.
func backend(plugin map[string]string, lists bool) map[string]string {
	plugin["plugin.yaml"] = strings.Replace(plugin["plugin.yaml"], "[agent, ui]", "[agent, ui, resource]", 1)
	document := `{"format":"omniview.plugin-describe/v1","id":"notes","capabilities":["resource"],` +
		`"traits":{"resource":[]}}`
	with := strings.TrimSuffix(document, "}") + `,"actions":[` +
		`{"id":"node-do-not-disrupt-on","params":["name","uid","count"],"text":["name","uid"],"required":["name","uid"]},` +
		`{"id":"node-do-not-disrupt-off","params":[],"text":[],"required":[]}]}`
	asked := ""
	if lists {
		asked = "\tif os.Getenv(\"OMNIVIEW_DESCRIBE_ACTIONS\") == \"1\" {\n\t\tfmt.Println(`" + with + "`)\n\t\treturn\n\t}\n"
	}
	return goFiles(plugin, "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\t_ = os.Args\n"+asked+
		"\tfmt.Println(`"+document+"`)\n}\n")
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
			plugin := backend(authored(t, source, item("nodeOn", tc.action)), true)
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
	report := looked(t, backend(authored(t, "export {}\n", item("on", fills), item("restartItem", mine)), false))
	require.Empty(t, silent(report), report.Findings)
	require.Equal(t, []string{"actions (the plugin's SDK does not list them; v0.82.0 or newer does)"},
		report.NotCompared)

	// An item that fills nothing may run an action of the plugin of the page.
	report = looked(t, backend(authored(t, "export {}\n", item("restartItem", mine)), true))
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

func TestACheckOfAnotherPluginsTypeNeverRuns(t *testing.T) {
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
		`type of kubernetes. Omniview runs a plugin's checks on its own connections only, so this one never runs.`},
		silent(report), report.Findings)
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
