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
