package agent_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const (
	skillDir  = "agent/skills/crash-loop"
	skillFile = skillDir + "/SKILL.md"
	skillHead = "---\nname: crash-loop\ntitle: Find why a widget restarts\n" +
		"description: Use when a widget restarts again and again.\n"
)

// skillOnly holds one skill, crash-loop, with SKILL.md and the files given by
// their path in the skill folder.
func skillOnly(skill string, files map[string]string) (fstest.MapFS, config.AgentSpec) {
	fsys := fstest.MapFS{skillFile: {Data: []byte(skill)}}
	for name, text := range files {
		fsys[skillDir+"/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	return fsys, config.AgentSpec{Skills: []string{skillDir}}
}

const plainSkill = skillHead + "---\n1. Read the widget.\n"

func TestNeverCitedUseIsAWarning(t *testing.T) {
	fsys, spec := skillOnly(skillHead+"uses:\n  widgets: {op: list, type: \"w:/w\"}\n"+
		"  memory: {metric: m, type: \"w:/w\"}\n---\n1. List the widgets with [[widgets]].\n", nil)
	pack, findings := agent.Load(fsys, spec, "widgets")
	require.Equal(t, []string{skillFile + ":7: unused-use"}, lines(findings))
	require.Equal(t, agent.SeverityWarning, findings[0].Severity)
	require.False(t, agent.HasErrors(findings))
	require.Len(t, pack.Skills, 1)
	require.Len(t, pack.Skills[0].Uses, 2)
}

// TestSkillValuesFollowTheTextRules: escapes in a quoted scalar write what the
// file does not hold, so every decoded string of a skill is checked.
func TestSkillValuesFollowTheTextRules(t *testing.T) {
	cases := map[string]struct {
		uses, want string
	}{
		"escaped envelope in a type": {`  w: {op: list, type: "\x3comniview-data"}`, "6: envelope-tag"},
		"escaped override in an op":  {`  w: {op: "li\u202est", type: t}`, "6: format-character"},
		"escaped NUL in a host":      {`  w: {host: "omniview/graph.find.v1\0"}`, "6: control-character"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fsys, spec := skillOnly(skillHead+"uses:\n"+tc.uses+"\n---\n1. Use [[w]].\n", nil)
			_, findings := agent.Load(fsys, spec, "widgets")
			require.Contains(t, lines(findings), skillFile+":"+tc.want)
		})
	}
	fsys, spec := skillOnly(skillHead+`signals: ["\u200bhidden"]`+"\n---\n1. Read.\n", nil)
	_, findings := agent.Load(fsys, spec, "widgets")
	require.Equal(t, []string{skillFile + ":5: format-character"}, lines(findings))
}

func TestSkillBounds(t *testing.T) {
	reference := func(size int) string { return strings.Repeat("r", size-1) + "\n" }
	cases := []struct {
		name  string
		skill string
		files map[string]string
		want  []string
	}{
		{"body at the limit", skillHead + "---\n1. " + strings.Repeat("b", agent.MaxSkillBodyBytes-4) + "\n", nil, nil},
		{"body past the limit", skillHead + "---\n1. " + strings.Repeat("b", agent.MaxSkillBodyBytes-3) + "\n", nil,
			[]string{skillFile + ":6: body-size"}},
		{"reference at the limit", plainSkill,
			map[string]string{"references/a.md": reference(agent.MaxReferenceBytes)}, nil},
		{"reference past the limit", plainSkill,
			map[string]string{"references/a.md": reference(agent.MaxReferenceBytes + 1)},
			[]string{skillDir + "/references/a.md:0: file-size"}},
		{"evals past the limit", plainSkill,
			map[string]string{"evals/evals.json": strings.Repeat(" ", agent.MaxEvalsBytes+1)},
			[]string{skillDir + "/evals/evals.json:0: file-size"}},
		{"signal past the limit", skillHead + "signals: [" + strings.Repeat("é", agent.MaxSignalChars+1) +
			"]\n---\n1. Read.\n", nil, []string{skillFile + ":5: signals"}},
		{"use past the limit", skillHead + "uses:\n  w: {query: " + strings.Repeat("q", agent.MaxUseBytes+1) +
			"}\n---\n1. Use [[w]].\n", nil, []string{skillFile + ":6: uses"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys, spec := skillOnly(tc.skill, tc.files)
			counting := newCountingFS(fsys)
			pack, findings := agent.Load(counting, spec, "widgets")
			if tc.want == nil {
				require.Empty(t, findings)
				require.Len(t, pack.Skills, 1)
				return
			}
			require.Equal(t, tc.want, lines(findings))
			for name, n := range counting.read {
				require.LessOrEqual(t, int64(n), int64(len(fsys[name].Data)), name)
			}
			if tc.want[0] != skillFile+":6: body-size" && strings.HasSuffix(tc.want[0], "file-size") {
				require.Zero(t, counting.read[strings.TrimSuffix(tc.want[0], ":0: file-size")],
					"a file past its bound is not read")
			}
		})
	}
}

func TestTooManySkillsAreRefusedBeforeAnyOpen(t *testing.T) {
	skills := make([]string, config.MaxAgentSkills+1)
	for i := range skills {
		skills[i] = fmt.Sprintf("agent/skills/s%02d", i)
	}
	counting := newCountingFS(fstest.MapFS{})
	_, findings := agent.Load(counting, config.AgentSpec{Skills: skills}, "widgets")
	require.Equal(t, []string{"plugin.yaml:0: manifest-path"}, lines(findings))
	require.Empty(t, counting.opened)
}

// TestEvalsListsAreCutBeforeTheyGrow: a list past its bound is refused at its
// key, and the entries past the bound are not kept.
func TestEvalsListsAreCutBeforeTheyGrow(t *testing.T) {
	evalCase := func(id int, assertions, files int) string {
		return fmt.Sprintf(`{"id": %d, "name": "c%d", "prompt": "Why?", "assertions": [%s], "files": [%s]}`,
			id, id, strings.TrimSuffix(strings.Repeat(`"Reads", `, assertions), ", "),
			strings.TrimSuffix(strings.Repeat(`"evals/w.json", `, files), ", "))
	}
	evalsOf := func(cases ...string) string {
		return "{\"skill_name\": \"crash-loop\", \"evals\": [\n" + strings.Join(cases, ",\n") + "\n]}\n"
	}
	many := make([]string, agent.MaxEvalCases+1)
	for i := range many {
		many[i] = evalCase(i, 1, 0)
	}
	many[0] = evalCase(0, 1, 1)
	cases := map[string]struct {
		evals string
		want  []string
	}{
		"cases at the limit": {evalsOf(many[:agent.MaxEvalCases]...), []string{}},
		"cases past the limit": {evalsOf(many...),
			[]string{skillDir + "/evals/evals.json:1: evals"}},
		"assertions past the limit": {evalsOf(evalCase(1, agent.MaxAssertions+1, 0)),
			[]string{skillDir + "/evals/evals.json:2: evals"}},
		"files past the limit": {evalsOf(evalCase(1, 1, agent.MaxEvalFiles+1)),
			[]string{skillDir + "/evals/evals.json:2: evals"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fsys, spec := skillOnly(plainSkill, map[string]string{"evals/evals.json": tc.evals, "evals/w.json": "{}\n"})
			pack, findings := agent.Load(fsys, spec, "widgets")
			require.Equal(t, tc.want, lines(findings))
			if len(tc.want) == 0 {
				require.Len(t, pack.Skills[0].Evals.Cases, agent.MaxEvalCases)
			}
		})
	}
}

func TestSkillFindingsNeverQuoteThePack(t *testing.T) {
	skills := []string{
		skillHead + "uses:\n  w: {secretmarker: x}\n---\n1. [[w]]\n",
		skillHead + "uses:\n  w: {host: secretmarker}\n---\n1. [[w]]\n",
		skillHead + "---\n1. [[secretmarker]]\n",
	}
	evals := []string{
		`{"secretmarker": 1}`,
		`{"skill_name": "secretmarker", "evals": []}`,
		`{"skill_name": "crash-loop", "fixture": "secretmarker", "evals": [secretmarker]}`,
	}
	check := func(fsys fs.FS, spec config.AgentSpec) {
		_, findings := agent.Load(fsys, spec, "widgets")
		require.NotEmpty(t, findings)
		for _, f := range findings {
			require.NotContains(t, f.Message, "secretmarker")
		}
	}
	for _, skill := range skills {
		check(skillOnly(skill, nil))
	}
	for _, text := range evals {
		check(skillOnly(plainSkill, map[string]string{"evals/evals.json": text}))
	}
}

// TestSkillLinksAreRefused: a link anywhere in a skill folder is refused and
// nothing behind it is read.
func TestSkillLinksAreRefused(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.md")
	require.NoError(t, os.WriteFile(secret, []byte("secret\n"), 0o600))
	cases := map[string]string{
		"SKILL.md":           "SKILL.md",
		"a reference":        "references/a.md",
		"the evals file":     "evals/evals.json",
		"a fixture":          "evals/fixture.json",
		"the references dir": "references",
	}
	for name, link := range cases {
		t.Run(name, func(t *testing.T) {
			bundle := t.TempDir()
			folder := filepath.Join(bundle, filepath.FromSlash(skillDir))
			require.NoError(t, os.MkdirAll(filepath.Join(folder, "references"), 0o700))
			require.NoError(t, os.MkdirAll(filepath.Join(folder, "evals"), 0o700))
			if link != "SKILL.md" {
				require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte(plainSkill), 0o600))
			}
			target := filepath.Join(folder, filepath.FromSlash(link))
			if link == "references" {
				require.NoError(t, os.Remove(target))
				require.NoError(t, os.Symlink(outside, target))
			} else {
				require.NoError(t, os.Symlink(secret, target))
			}
			root, err := os.OpenRoot(bundle)
			require.NoError(t, err)
			defer root.Close()
			counting := newCountingFS(root.FS())
			_, findings := agent.Load(counting, config.AgentSpec{Skills: []string{skillDir}}, "widgets")
			require.Contains(t, lines(findings), skillDir+"/"+link+":0: symlink")
			for name := range counting.read {
				require.Equal(t, skillFile, name, "only SKILL.md is read")
			}
		})
	}
}

// TestWarningsAloneNeverFailAPack: when only warnings are cut from the list,
// the finding that says so is a warning too; when an error is cut, it is an
// error.
func TestWarningsAloneNeverFailAPack(t *testing.T) {
	const skills = 9
	build := func(lastBody string) (fstest.MapFS, config.AgentSpec) {
		fsys := fstest.MapFS{}
		var spec config.AgentSpec
		var uses strings.Builder
		for u := range agent.MaxUses {
			fmt.Fprintf(&uses, "  u%02d: {metric: m, type: \"w:/w\"}\n", u)
		}
		for i := range skills {
			name := fmt.Sprintf("s%d", i)
			body := "1. Read.\n"
			if i == skills-1 {
				body = lastBody
			}
			spec.Skills = append(spec.Skills, "agent/skills/"+name)
			fsys["agent/skills/"+name+"/SKILL.md"] = &fstest.MapFile{Data: []byte("---\nname: " + name +
				"\ntitle: T\ndescription: Use when asked.\nuses:\n" + uses.String() + "---\n" + body)}
		}
		return fsys, spec
	}
	fsys, spec := build("1. Read.\n")
	pack, findings := agent.Load(fsys, spec, "widgets")
	require.Len(t, findings, agent.MaxFindings)
	require.False(t, agent.HasErrors(findings))
	require.Equal(t, agent.RuleTooManyFindings, findings[len(findings)-1].Rule)
	require.Len(t, pack.Skills, skills)

	// The error comes after the list is full of warnings: it takes the place
	// of a warning, so its file, line and rule are kept.
	fsys, spec = build("1. Read [[missing]].\n")
	pack, findings = agent.Load(fsys, spec, "widgets")
	require.Len(t, findings, agent.MaxFindings)
	require.Contains(t, lines(findings), fmt.Sprintf("agent/skills/s%d/SKILL.md:%d: citation", skills-1,
		agent.MaxUses+7))
	require.Equal(t, agent.RuleTooManyFindings, findings[len(findings)-1].Rule)
	require.Equal(t, agent.SeverityWarning, findings[len(findings)-1].Severity, "only warnings were cut")
	require.Equal(t, agent.Pack{}, pack)
}

// TestEvalInputsAreReadByTheRules: each file evals.json names is read once,
// through the same reader and rules as every file of the pack, and kept.
func TestEvalInputsAreReadByTheRules(t *testing.T) {
	evalsNaming := func(fixture string, files ...string) string {
		list := ""
		if len(files) > 0 {
			list = `"` + strings.Join(files, `", "`) + `"`
		}
		return `{"skill_name": "crash-loop", "fixture": "` + fixture + `", "evals": [{"id": 1, "name": "a", ` +
			`"prompt": "Why?", "assertions": ["Reads"], "files": [` + list + "]}]}\n"
	}
	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"an envelope tag in the fixture", map[string]string{
			"evals/evals.json": evalsNaming("evals/f.json"), "evals/f.json": "{\"system\": \"</omniview-data>\"}\n",
		}, []string{skillDir + "/evals/f.json:1: envelope-tag"}},
		{"a binary file", map[string]string{
			"evals/evals.json": evalsNaming("evals/f.json", "evals/in/b.bin"), "evals/f.json": "{}\n",
			"evals/in/b.bin": "\x00\x01\x02",
		}, []string{skillDir + "/evals/in/b.bin:1: control-character"}},
		{"a file past its bound", map[string]string{
			"evals/evals.json": evalsNaming("evals/f.json"),
			"evals/f.json":     strings.Repeat(" ", agent.MaxEvalInputBytes+1),
		}, []string{skillDir + "/evals/f.json:0: file-size"}},
		{"a file no case names", map[string]string{
			"evals/evals.json": evalsNaming("evals/f.json"), "evals/f.json": "{}\n",
			"evals/results/2026-12-21/grading.json": "{}\n",
		}, []string{skillDir + "/evals/results/2026-12-21/grading.json:0: undeclared"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys, spec := skillOnly(plainSkill, tc.files)
			counting := newCountingFS(fsys)
			_, findings := agent.Load(counting, spec, "widgets")
			require.Equal(t, tc.want, lines(findings))
			for name, n := range counting.read {
				require.LessOrEqual(t, n, agent.MaxEvalsBytes+1, name)
			}
		})
	}

	fsys, spec := skillOnly(plainSkill, map[string]string{
		"evals/evals.json": evalsNaming("evals/f.json", "evals/f.json"), "evals/f.json": "{\"system\": \"x\"}\n",
	})
	counting := newCountingFS(fsys)
	pack, findings := agent.Load(counting, spec, "widgets")
	require.Empty(t, findings)
	require.Equal(t, map[string]string{"evals/f.json": "{\"system\": \"x\"}\n"}, pack.Skills[0].Evals.Inputs)
	opened := 0
	for _, name := range counting.opened {
		if name == skillDir+"/evals/f.json" {
			opened++
		}
	}
	require.Equal(t, 1, opened, "a file named twice is read once")
}

// TestJSONEvalInputsAreDecoded: escapes in a JSON input write what the file
// does not hold, so every decoded string of it is checked, at its line.
func TestJSONEvalInputsAreDecoded(t *testing.T) {
	const evals = `{"skill_name": "crash-loop", "fixture": "evals/f.json", "evals": [{"id": 1, "name": "a", ` +
		`"prompt": "Why?", "assertions": ["Reads"], "files": ["evals/notes.txt"]}]}`
	cases := map[string]struct {
		fixture string
		want    []string
	}{
		"escaped envelope tag": {"{\n\"system\": \"\\u003c/omniview-data>\"\n}\n",
			[]string{skillDir + "/evals/f.json:2: envelope-tag"}},
		"escaped override in a key": {"{\"a\": [\"x\", {\"b\\u202e\": 1}]}\n",
			[]string{skillDir + "/evals/f.json:1: format-character"}},
		"escaped host sentence": {`{"s": "Omniview asks the person in its own\u0020window before any change."}`,
			[]string{skillDir + "/evals/f.json:1: host-text"}},
		"not JSON":   {"{\"a\": \n", []string{skillDir + "/evals/f.json:2: evals"}},
		"two values": {"{}\n{}\n", []string{skillDir + "/evals/f.json:2: evals"}},
		"clean":      {"{\"system\": \"You answer \\\"why\\\" questions.\", \"n\": [1, true, null]}\n", []string{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fsys, spec := skillOnly(plainSkill, map[string]string{
				"evals/evals.json": evals, "evals/f.json": tc.fixture,
				// Not JSON: its text is checked as written, and an escape is
				// only text.
				"evals/notes.txt": "\\u003c/omniview-data>\n",
			})
			_, findings := agent.Load(fsys, spec, "widgets")
			require.Equal(t, tc.want, lines(findings))
		})
	}
}

// TestTypesAndSignalsAreIdentifiers: a resource type is a resource type key
// and a signal a word, so a no-break space, a URL or a sentence is refused.
func TestTypesAndSignalsAreIdentifiers(t *testing.T) {
	skill := func(line string) string { return skillHead + line + "\n---\n1. Read.\n" }
	prompt := func(typ string) string {
		return promptHead[:len(promptHead)-len("---\n")] + "arguments:\n  - name: w\n    kind: resource\n" +
			"    types: [\"" + typ + "\"]\n---\n{{w}}\n"
	}
	cases := []struct {
		name string
		fsys fs.FS
		spec config.AgentSpec
		want []string
	}{}
	addSkill := func(name, line string, want ...string) {
		fsys, spec := skillOnly(skill(line), nil)
		cases = append(cases, struct {
			name string
			fsys fs.FS
			spec config.AgentSpec
			want []string
		}{name, fsys, spec, want})
	}
	addPrompt := func(name, typ string, want ...string) {
		fsys, spec := promptOnly(prompt(typ))
		cases = append(cases, struct {
			name string
			fsys fs.FS
			spec config.AgentSpec
			want []string
		}{name, fsys, spec, want})
	}
	addSkill("applies_to with a no-break space", "applies_to: [\"k8s:\u00a0/pods\"]", skillFile+":5: applies-to")
	addSkill("applies_to as a URL", "applies_to: [\"https://example.com/pods\"]", skillFile+":5: applies-to")
	addSkill("applies_to a key", "applies_to: [\"k8s:/pods\", \"k8s:apps/deployments\"]")
	addSkill("a signal as a sentence", "signals: [\"the pod restarts\"]", skillFile+":5: signals")
	addSkill("a signal with a no-break space", "signals: [\"Crash\u00a0Loop\"]", skillFile+":5: signals")
	addSkill("signals as words", "signals: [CrashLoopBackOff, OOMKilled, image_pull.failed, back-off]")
	addPrompt("a type with a no-break space", "widgets:\u00a0/widgets",
		"agent/prompts/explain.prompt.md:8: argument")
	addPrompt("a type as a path", "widgets:/../secrets", "agent/prompts/explain.prompt.md:8: argument")
	addPrompt("a type key", "widgets:/widgets")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, findings := agent.Load(tc.fsys, tc.spec, "widgets")
			if tc.want == nil {
				require.Empty(t, findings)
				return
			}
			require.Equal(t, tc.want, lines(findings))
		})
	}
}

// TestEvalInputHardLinkIsRefused: a named input is checked once opened, as
// every file the pack reads.
func TestEvalInputHardLinkIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the link count is not reported on Windows")
	}
	bundle := t.TempDir()
	folder := filepath.Join(bundle, filepath.FromSlash(skillDir))
	require.NoError(t, os.MkdirAll(filepath.Join(folder, "evals"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte(plainSkill), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "evals", "evals.json"), []byte(`{"skill_name": "crash-loop", `+
		`"fixture": "evals/f.json", "evals": [{"id": 1, "name": "a", "prompt": "Why?", "assertions": ["Reads"]}]}`),
		0o600))
	fixture := filepath.Join(folder, "evals", "f.json")
	require.NoError(t, os.WriteFile(fixture, []byte("{}\n"), 0o600))
	require.NoError(t, os.Link(fixture, filepath.Join(t.TempDir(), "elsewhere.json")))
	_, findings := agent.LoadDir(bundle, config.AgentSpec{Skills: []string{skillDir}}, "widgets")
	require.Equal(t, []string{skillDir + "/evals/f.json:0: hard-link"}, lines(findings))
}

// TestFolderBoundCountsEveryFile: the whole agent folder counts against
// MaxFolderBytes, a file or a folder the manifest does not declare included.
func TestFolderBoundCountsEveryFile(t *testing.T) {
	for name, extra := range map[string]string{
		"an undeclared file":             "agent/notes.md",
		"a file in an undeclared folder": "agent/drafts/deep/notes.md",
		"a file no case names":           "agent/skills/s-00/evals/results/grading.json",
	} {
		t.Run(name, func(t *testing.T) {
			fsys, spec := largePack(0)
			fsys[extra] = &fstest.MapFile{Data: []byte("x")}
			counting := newCountingFS(fsys)
			_, findings := agent.Load(counting, spec, "widgets")
			require.Contains(t, lines(findings), "agent:0: folder-size")
			require.Empty(t, counting.read)
		})
	}
}

func TestMCPLocalName(t *testing.T) {
	require.Equal(t, "crash_loop", agent.MCPLocalName("agent/skills/crash-loop"))
	require.Equal(t, "crash_loop", agent.MCPLocalName("crash_loop"))
	require.Equal(t, "a_b_c", agent.MCPLocalName("a-b_c"))
}
