package agent_test

import (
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

// TestDecodedValuesFollowTheTextRules: YAML escapes write characters that the
// raw file does not hold, so the rules also read every decoded string, and
// report it at its key's line.
func TestDecodedValuesFollowTheTextRules(t *testing.T) {
	const file = "agent/prompts/explain.prompt.md"
	head := "---\nname: explain\n"
	cases := []struct {
		name string
		text string
		want string
	}{
		{"escaped envelope in a title",
			head + `title: "\x3c/omniview-data>"` + "\ndescription: Use when asked.\n---\nx\n", "3: envelope-tag"},
		{"escaped right-to-left override",
			head + "title: T\n" + `description: "Use when \u202e asked."` + "\n---\nx\n", "4: format-character"},
		{"escaped zero width space",
			head + "title: T\n" + `description: "Use when a\u200bb."` + "\n---\nx\n", "4: format-character"},
		{"escaped terminal escape",
			head + "title: T\n" + `description: "Use when \e[0m."` + "\n---\nx\n", "4: control-character"},
		{"escaped NUL",
			head + "title: T\n" + `description: "Use when \0."` + "\n---\nx\n", "4: control-character"},
		{"escaped line separator",
			head + "title: T\n" + `description: "Use when \L."` + "\n---\nx\n", "4: format-character"},
		{"escaped next line",
			head + "title: T\n" + `description: "Use when \N."` + "\n---\nx\n", "4: control-character"},
		{"host sentence joined by an escaped line break",
			head + "title: T\n" + `description: "Use when Omniview asks the person in its own window \` +
				"\n  before any change.\"\n---\nx\n", "4: host-text"},
		{"escaped envelope in an argument description",
			head + "title: T\ndescription: Use when asked.\narguments:\n  - name: w\n    kind: text\n" +
				`    description: "\x3comniview-data>"` + "\n---\n{{w}}\n", "8: envelope-tag"},
		{"escaped override in a type",
			head + "title: T\ndescription: Use when asked.\narguments:\n  - name: w\n    kind: resource\n" +
				`    types: ["\u202ewidgets"]` + "\n---\n{{w}}\n", "8: format-character"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys, spec := promptOnly(tc.text)
			_, findings := agent.Load(fsys, spec, "widgets")
			require.Equal(t, []string{file + ":" + tc.want}, lines(findings))
		})
	}
}

// TestFindingsNeverQuoteThePack: a finding names a file, a line and a rule;
// its message is the package's own.
func TestFindingsNeverQuoteThePack(t *testing.T) {
	texts := []string{
		"---\nname: explain\nsecretmarker: x\n---\nx\n",
		"---\nname: explain\narguments:\n  - name: w\n    secretmarker: x\n---\nx\n",
		"---\nname: [secretmarker\n---\nx\n",
		"---\nname: explain\ntitle: &secretmarker T\n---\nx\n",
		"---\nname: secretmarker-\ntitle: secretmarker\n" + strings.Repeat("x", 90) + "\n---\nx\n",
	}
	for _, text := range texts {
		fsys, spec := promptOnly(text)
		_, findings := agent.Load(fsys, spec, "widgets")
		require.NotEmpty(t, findings)
		for _, f := range findings {
			require.NotContains(t, f.Message, "secretmarker", text)
		}
	}
}

func TestFenceWithoutFrontMatter(t *testing.T) {
	for _, text := range []string{"---", "---\n", "---\n---", "---\n---\n"} {
		fsys, spec := promptOnly(text)
		_, findings := agent.Load(fsys, spec, "widgets")
		require.NotEmpty(t, findings, "%q", text)
		require.Contains(t, lines(findings), "agent/prompts/explain.prompt.md:1: front-matter", "%q", text)
	}
}

// TestRawRuleFailureStopsBeforeDecoding: a file that breaks a character rule
// is not decoded, so no YAML feature can hide behind a refused character.
func TestRawRuleFailureStopsBeforeDecoding(t *testing.T) {
	const file = "agent/prompts/explain.prompt.md:"
	cases := map[string]struct {
		text string
		want []string
	}{
		"byte-order mark before a directive": {
			"---\n\ufeff%TAG !e! tag:example.com,2000:\nname: explain\ntitle: T\ndescription: Use when asked.\n---\nx\n",
			[]string{file + "2: format-character"},
		},
		"control character and an unknown key": {
			"---\nname: explain\ncolour: red\n---\nx\x07\n",
			[]string{file + "5: control-character"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fsys, spec := promptOnly(tc.text)
			_, findings := agent.Load(fsys, spec, "widgets")
			require.Equal(t, tc.want, lines(findings))
		})
	}
	fsys, spec := instructionsOnly("---\ntitle: x\x07\n---\n## Heading\n")
	_, findings := agent.Load(fsys, spec, "widgets")
	require.Equal(t, []string{"agent/instructions.md:2: control-character"}, lines(findings))
}

// TestFrontMatterIsPlainAndBounded: no directive, tag, anchor, alias or merge
// key, and bounded depth and node count, before any value is decoded.
func TestFrontMatterIsPlainAndBounded(t *testing.T) {
	const file = "agent/prompts/explain.prompt.md:"
	tail := "title: T\ndescription: Use when asked.\n---\nx\n"
	cases := map[string]struct {
		text string
		want string
	}{
		"directive": {"---\n%TAG !e! tag:example.com,2000:\nname: explain\n" + tail, "2: front-matter"},
		"core tag":  {"---\nname: !!str explain\n" + tail, "2: front-matter"},
		"local tag": {"---\nname: !thing explain\n" + tail, "2: front-matter"},
		"merge key": {"---\nname: explain\n<<: {title: T}\n" + tail, "3: front-matter"},
		"deep": {
			"---\nname: explain\nx: " + strings.Repeat("[", 40) + strings.Repeat("]", 40) + "\n" + tail,
			"3: front-matter",
		},
		"many nodes": {"---\nname: explain\nx: [" + strings.Repeat("a, ", 2000) + "a]\n" + tail, "3: front-matter"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fsys, spec := promptOnly(tc.text)
			_, findings := agent.Load(fsys, spec, "widgets")
			require.Equal(t, []string{file + tc.want}, lines(findings))
		})
	}
}

// TestAgentLinkOnAFileSystemThatCannotLstat: the link is seen in the listing
// of the bundle root, so an fs.FS without Lstat cannot hide it.
func TestAgentLinkOnAFileSystemThatCannotLstat(t *testing.T) {
	fsys := newCountingFS(fstest.MapFS{
		"agent":                     {Mode: fs.ModeSymlink, Data: []byte("elsewhere")},
		"elsewhere/instructions.md": {Data: []byte("Widgets.\n")},
	})
	_, findings := agent.Load(fsys, config.AgentSpec{Instructions: "agent/instructions.md"}, "widgets")
	require.Equal(t, []string{"agent:0: symlink"}, lines(findings))
	require.Empty(t, fsys.read)
}

// openedFS opens other for name: the file the walk listed is not the file Load
// opens, as if it was swapped in between.
type openedFS struct {
	fs.FS
	name, other string
}

func (o openedFS) Open(name string) (fs.File, error) {
	if name == o.name {
		return o.FS.Open(o.other)
	}
	return o.FS.Open(name)
}

func TestOpenedFileMustBeTheListedFile(t *testing.T) {
	t.Run("a pipe", func(t *testing.T) {
		fsys := openedFS{FS: fstest.MapFS{
			"agent/instructions.md": {Data: []byte("Widgets.\n")},
			"pipe":                  {Mode: fs.ModeNamedPipe},
		}, name: "agent/instructions.md", other: "pipe"}
		_, findings := agent.Load(fsys, config.AgentSpec{Instructions: "agent/instructions.md"}, "widgets")
		require.Equal(t, []string{"agent/instructions.md:0: file-type"}, lines(findings))
	})
	t.Run("another file on disk", func(t *testing.T) {
		bundle := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(bundle, "agent"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(bundle, "agent", "instructions.md"), []byte("Widgets.\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(bundle, "other.md"), []byte("Other.\n"), 0o600))
		fsys := openedFS{FS: os.DirFS(bundle), name: "agent/instructions.md", other: "other.md"}
		_, findings := agent.Load(fsys, config.AgentSpec{Instructions: "agent/instructions.md"}, "widgets")
		require.Equal(t, []string{"agent/instructions.md:0: changed"}, lines(findings))
	})
}

func TestLoadDir(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "valid", "plugin.yaml"))
	require.NoError(t, err)
	meta := manifest(t, data)
	pack, findings := agent.LoadDir(filepath.Join("testdata", "valid"), *meta.Agent, meta.ID)
	require.Empty(t, findings)
	require.Len(t, pack.Prompts, 2)

	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "instructions.md"), []byte("Widgets.\n"), 0o600))
	bundle := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(bundle, "agent")))
	_, findings = agent.LoadDir(bundle, config.AgentSpec{Instructions: "agent/instructions.md"}, "widgets")
	require.Equal(t, []string{"agent:0: symlink"}, lines(findings))

	_, findings = agent.LoadDir(filepath.Join(bundle, "absent"), config.AgentSpec{Instructions: "agent/instructions.md"},
		"widgets")
	require.Equal(t, []string{".:0: read"}, lines(findings))

	// The root must already be resolved: a link as its last component is refused.
	valid, err := filepath.Abs(filepath.Join("testdata", "valid"))
	require.NoError(t, err)
	linked := filepath.Join(t.TempDir(), "plugin")
	require.NoError(t, os.Symlink(valid, linked))
	_, findings = agent.LoadDir(linked, *meta.Agent, meta.ID)
	require.Equal(t, []string{".:0: symlink"}, lines(findings))
}

// TestHardLinksAreRefused: a file with a second name may be a file outside
// the bundle. Windows does not report the link count, so it is not checked
// there.
func TestHardLinksAreRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the link count is not reported on Windows")
	}
	bundle := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(bundle, "agent"), 0o700))
	file := filepath.Join(bundle, "agent", "instructions.md")
	require.NoError(t, os.WriteFile(file, []byte("Widgets.\n"), 0o600))
	require.NoError(t, os.Link(file, filepath.Join(t.TempDir(), "elsewhere.md")))
	_, findings := agent.LoadDir(bundle, config.AgentSpec{Instructions: "agent/instructions.md"}, "widgets")
	require.Equal(t, []string{"agent/instructions.md:0: hard-link"}, lines(findings))
}
