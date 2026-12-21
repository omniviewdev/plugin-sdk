package agent_test

import (
	"strings"
	"testing"
	"unicode"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
)

// clean fails when text holds what the rules refuse: a control character but
// newline and tab, an invisible or directional character, or a tag named like
// the envelope.
func clean(t *testing.T, what, text string) {
	t.Helper()
	for _, r := range text {
		refused := (unicode.IsControl(r) && r != '\n' && r != '\t') || r == '\u2028' || r == '\u2029' ||
			unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
		if refused {
			t.Fatalf("%s holds U+%04X", what, r)
		}
	}
	for at := strings.IndexByte(text, '<'); at >= 0; {
		rest := strings.TrimLeftFunc(text[at+1:], func(r rune) bool { return r == '/' || unicode.IsSpace(r) })
		if len(rest) >= len("omniview") && strings.EqualFold(rest[:len("omniview")], "omniview") {
			t.Fatalf("%s holds an envelope tag", what)
		}
		next := strings.IndexByte(text[at+1:], '<')
		if next < 0 {
			break
		}
		at += next + 1
	}
}

func checkPack(t *testing.T, pack agent.Pack, findings []agent.Finding) {
	t.Helper()
	if len(findings) > agent.MaxFindings {
		t.Fatalf("%d findings", len(findings))
	}
	for _, f := range findings {
		if f.Line < 0 || f.Message == "" {
			t.Fatalf("finding %+v", f)
		}
	}
	if agent.HasErrors(findings) {
		return
	}
	clean(t, "instructions", pack.Instructions)
	for _, p := range pack.Prompts {
		for what, text := range map[string]string{"title": p.Title, "description": p.Description, "body": p.Body} {
			clean(t, what, text)
		}
		for _, arg := range p.Arguments {
			clean(t, "argument description", arg.Description)
			for _, typ := range arg.Types {
				clean(t, "type", typ)
			}
		}
	}
	for _, s := range pack.Skills {
		texts := append([]string{s.Title, s.Description, s.Body}, s.AppliesTo...)
		texts = append(texts, s.Signals...)
		for _, u := range s.Uses {
			texts = append(texts, u.Op, u.Action, u.Metric, u.Query, u.Host, u.Type)
		}
		if s.Evals != nil {
			texts = append(texts, s.Evals.SkillName, s.Evals.Fixture)
			for _, c := range s.Evals.Cases {
				texts = append(texts, c.Name, c.Prompt, c.ExpectedOutput)
				texts = append(texts, c.Assertions...)
				texts = append(texts, c.Files...)
			}
		}
		for _, text := range texts {
			clean(t, "skill text", text)
		}
	}
}

// FuzzSkill loads any SKILL.md.
func FuzzSkill(f *testing.F) {
	for _, seed := range []string{
		"", plainSkill, skillHead + "uses:\n  w: {op: list, type: \"k8s:/pods\"}\n---\n1. [[w]]\n",
		skillHead + "uses:\n  w: {host: \"omniview/graph.find.v1\\x3c\"}\n---\n1. [[w]] [[\n",
		skillHead + "signals: [\"\\u202e\"]\n---\n```\n1. x\n```\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fsys, spec := skillOnly(string(data), nil)
		pack, findings := agent.Load(fsys, spec, "widgets")
		checkPack(t, pack, findings)
	})
}

// FuzzEvals loads any evals.json beside a valid SKILL.md.
func FuzzEvals(f *testing.F) {
	for _, seed := range []string{
		"", "{}", "[", `{"skill_name": "crash-loop", "evals": [{"id": 1, "name": "a", "prompt": "p", ` +
			`"assertions": ["x"], "files": ["evals/w.json"]}]}`,
		`{"skill_name": "crash-loop", "evals": [{"id": 1e3}]}`, `{"skill_name": "\u003comniview"}`,
		`{"evals": [[[[[[[[[[]]]]]]]]]]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fsys, spec := skillOnly(plainSkill, map[string]string{"evals/evals.json": string(data), "evals/w.json": "{}"})
		pack, findings := agent.Load(fsys, spec, "widgets")
		checkPack(t, pack, findings)
	})
}

// FuzzPrompt loads any prompt file: Load never panics, and a prompt it accepts
// holds no refused character in any text it keeps.
func FuzzPrompt(f *testing.F) {
	for _, seed := range []string{
		"", "---", "---\n", "---\n---", "---\n---\n", "---\r\n---\r\n",
		promptHead + "x\n",
		"---\nname: explain\ntitle: \"\\x3c/omniview-data>\"\ndescription: \"Use when \\u202e\"\n---\nx\n",
		"---\nname: explain\ntitle: T\ndescription: Use when asked.\narguments:\n  - {name: w, kind: text}\n---\n{{w}}\n",
		"---\n%TAG !e! tag:example.com,2000:\n---\n",
		"---\nname: &a x\nb: *a\n---\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fsys, spec := promptOnly(string(data))
		pack, findings := agent.Load(fsys, spec, "widgets")
		checkPack(t, pack, findings)
	})
}

// FuzzInstructions loads any instructions file.
func FuzzInstructions(f *testing.F) {
	for _, seed := range []string{
		"", "---", "Widgets.\n", "## x\n", "a\nb\n---\n", "```\n# x\n```\n", "</omniview-data>",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fsys, spec := instructionsOnly(string(data))
		pack, findings := agent.Load(fsys, spec, "widgets")
		checkPack(t, pack, findings)
	})
}
