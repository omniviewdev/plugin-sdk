package agent_test

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const (
	packPrompts = config.MaxAgentPrompts
	packSkills  = config.MaxAgentSkills
)

// largePack generates the largest pack the bounds allow in number: 32
// prompts and 64 skills of 32 uses each, every use cited, and an evals.json
// naming a fixture. References fill the pack to MaxFolderBytes+extra bytes in
// all.
func largePack(extra int) (fstest.MapFS, config.AgentSpec) {
	fsys := fstest.MapFS{}
	var spec config.AgentSpec
	total := 0
	add := func(name, text string) {
		fsys[name] = &fstest.MapFile{Data: []byte(text)}
		total += len(text)
	}
	for i := range packPrompts {
		name := fmt.Sprintf("p%02d", i)
		p := "agent/prompts/" + name + config.AgentPromptSuffix
		spec.Prompts = append(spec.Prompts, p)
		add(p, fmt.Sprintf("---\nname: %s\ntitle: Prompt %d\ndescription: Use when the person asks about "+
			"widget %d.\n---\nExplain widget %d.\n", name, i, i, i))
	}
	for i := range packSkills {
		name := fmt.Sprintf("s-%02d", i)
		folder := "agent/skills/" + name
		spec.Skills = append(spec.Skills, folder)
		var uses, cites strings.Builder
		for u := range agent.MaxUses {
			fmt.Fprintf(&uses, "  u%02d: {op: list, type: \"widgets:/widgets\"}\n", u)
			fmt.Fprintf(&cites, " [[u%02d]]", u)
		}
		add(folder+"/SKILL.md", fmt.Sprintf("---\nname: %s\ntitle: Skill %d\ndescription: Use when widget %d "+
			"needs care.\nuses:\n%s---\n1. Use%s.\n", name, i, i, uses.String(), cites.String()))
	}
	add("agent/skills/s-00/evals/evals.json", `{"skill_name": "s-00", "fixture": "evals/fixture.json", "evals": `+
		`[{"id": 1, "name": "one", "prompt": "Why?", "assertions": ["Reads the widget"]}]}`+"\n")
	add("agent/skills/s-00/evals/fixture.json", `{"system": "You answer questions about widgets."}`+"\n")
	line := strings.Repeat("a", 63) + "\n"
	reference := strings.Repeat(line, agent.MaxReferenceBytes/len(line))
	left := agent.MaxFolderBytes + extra - total
	for n := 0; left > 0; n++ {
		size := min(left, agent.MaxReferenceBytes)
		add(fmt.Sprintf("agent/skills/s-%02d/references/r%d.md", n/agent.MaxReferences, n%agent.MaxReferences),
			reference[:size])
		left -= size
	}
	return fsys, spec
}

// BenchmarkLoad loads the largest pack: 32 prompts, 64 skills of 32 uses
// each and references, 1 MiB in all.
func BenchmarkLoad(b *testing.B) {
	fsys, spec := largePack(0)
	if _, findings := agent.Load(fsys, spec, "widgets"); len(findings) > 0 {
		b.Fatalf("the generated pack has findings: %v", lines(findings))
	}
	b.ReportAllocs()
	for b.Loop() {
		agent.Load(fsys, spec, "widgets")
	}
}

// TestFolderBoundIsReachedExactly: a pack of exactly MaxFolderBytes loads,
// and one byte more is refused before any file is read.
func TestFolderBoundIsReachedExactly(t *testing.T) {
	fsys, spec := largePack(0)
	counting := newCountingFS(fsys)
	pack, findings := agent.Load(counting, spec, "widgets")
	require.Empty(t, findings)
	require.Len(t, pack.Prompts, packPrompts)
	require.Len(t, pack.Skills, packSkills)
	require.Len(t, pack.Skills[0].Uses, agent.MaxUses)
	read := 0
	for _, n := range counting.read {
		read += n
	}
	require.Equal(t, agent.MaxFolderBytes, read)

	fsys, spec = largePack(1)
	counting = newCountingFS(fsys)
	_, findings = agent.Load(counting, spec, "widgets")
	require.Equal(t, []string{"agent:0: folder-size"}, lines(findings))
	require.Empty(t, counting.read)
}

// TestFolderBoundIsChargedWhileReading: when the listed sizes say less than
// the files hold, the bound is charged by what is read. A pack of exactly
// MaxFolderBytes loads; one byte more is refused after exactly
// MaxFolderBytes+1 bytes are read.
func TestFolderBoundIsChargedWhileReading(t *testing.T) {
	for extra, want := range map[int][]string{0: {}, 1: {"agent:0: folder-size"}} {
		fsys, spec := largePack(extra)
		counting := newCountingFS(zeroSizeFS{fsys})
		_, findings := agent.Load(counting, spec, "widgets")
		require.Equal(t, want, lines(findings), "extra %d", extra)
		read := 0
		for _, n := range counting.read {
			read += n
		}
		require.Equal(t, agent.MaxFolderBytes+extra, read, "extra %d", extra)
	}
}

// zeroSizeFS says that every file is empty, in its listing and once opened.
type zeroSizeFS struct{ fsys fs.FS }

type zeroSizeInfo struct{ fs.FileInfo }

func (zeroSizeInfo) Size() int64 { return 0 }

type zeroSizeEntry struct{ fs.DirEntry }

func (e zeroSizeEntry) Info() (fs.FileInfo, error) {
	info, err := e.DirEntry.Info()
	if err != nil {
		return nil, err
	}
	return zeroSizeInfo{info}, nil
}

type zeroSizeFile struct{ fs.File }

func (f zeroSizeFile) Stat() (fs.FileInfo, error) {
	info, err := f.File.Stat()
	if err != nil {
		return nil, err
	}
	return zeroSizeInfo{info}, nil
}

func (f zeroSizeFile) ReadDir(n int) ([]fs.DirEntry, error) {
	dir, ok := f.File.(fs.ReadDirFile)
	if !ok {
		return nil, fs.ErrInvalid
	}
	entries, err := dir.ReadDir(n)
	for i, entry := range entries {
		entries[i] = zeroSizeEntry{entry}
	}
	return entries, err
}

func (z zeroSizeFS) Open(name string) (fs.File, error) {
	file, err := z.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return zeroSizeFile{file}, nil
}
