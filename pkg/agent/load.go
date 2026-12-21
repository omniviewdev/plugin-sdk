package agent

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

const (
	agentDir     = config.AgentDir
	manifestFile = "plugin.yaml"
	// readDirBatch bounds the entries one ReadDir call returns.
	readDirBatch = 64
)

type member int

const (
	memberInstructions member = iota + 1
	memberPrompt
	memberSkill
)

type loader struct {
	fsys fs.FS
	c    findings
	pack Pack
	// declared maps each declared path to its member, and ancestors holds the
	// folders on the way to them, which the walk lists.
	declared  map[string]member
	ancestors map[string]bool
	// found holds the size of each declared file the walk found as a regular
	// file, and each declared skill folder it found; refused holds the
	// declared paths the walk already reported.
	found     map[string]int64
	refused   map[string]bool
	entries   int
	readBytes int
}

// Load reads the agent pack that spec declares from fsys, the plugin bundle
// root. It returns the pack, or the zero Pack and the findings when any
// finding is an error. Findings are sorted by file, then line, then rule.
//
// Load checks spec and pluginID before it opens anything. It lists the folders
// under agent/ on the way to the declared paths and reports an entry the
// manifest does not declare, a symbolic link and a missing path. It opens a
// declared file only when its listed size is within the file's bound and the
// sizes of all declared files are within MaxFolderBytes, and reads at most the
// bound whatever the file says its size is.
//
// For a folder on disk, pass the fs.FS of an os.Root opened at the bundle:
// it refuses a path that leaves the root at the moment of the open, so a link
// put in place after the walk still cannot lead out.
func Load(fsys fs.FS, spec config.AgentSpec, pluginID string) (Pack, []Finding) {
	l := loader{fsys: fsys}
	l.load(spec, pluginID)
	found := l.c.sorted()
	if HasErrors(found) {
		return Pack{}, found
	}
	return l.pack, found
}

func (l *loader) load(spec config.AgentSpec, pluginID string) {
	if ident.CheckPluginID(pluginID) != nil {
		l.c.errorf(manifestFile, 0, RulePluginID, "the plugin id is not one an agent pack can be served under")
		return
	}
	if err := spec.Validate(); err != nil {
		l.c.errorf(manifestFile, 0, RuleManifestPath, "%v", err)
		return
	}
	l.declare(spec)
	if !l.walkRoot() {
		return
	}
	for p := range l.declared {
		if _, ok := l.found[p]; !ok && !l.refused[p] {
			l.c.errorf(p, 0, RuleMissing, "the manifest declares this path and the bundle does not have it")
		}
	}
	var total int64
	for p, size := range l.found {
		if l.declared[p] != memberSkill {
			total += size
		}
	}
	if total > MaxFolderBytes {
		l.c.errorf(agentDir, 0, RuleFolderSize, "the files of the pack must be at most %d bytes together",
			MaxFolderBytes)
		return
	}
	if _, ok := l.found[spec.Instructions]; ok {
		l.loadInstructions(spec.Instructions)
	}
	for _, p := range spec.Prompts {
		if _, ok := l.found[p]; ok {
			l.loadPrompt(p)
		}
	}
}

func (l *loader) declare(spec config.AgentSpec) {
	l.declared = make(map[string]member, len(spec.Prompts)+len(spec.Skills)+1)
	l.ancestors = map[string]bool{}
	l.found = map[string]int64{}
	l.refused = map[string]bool{}
	add := func(p string, m member) {
		l.declared[p] = m
		for dir := path.Dir(p); dir != agentDir && dir != "."; dir = path.Dir(dir) {
			l.ancestors[dir] = true
		}
	}
	if spec.Instructions != "" {
		add(spec.Instructions, memberInstructions)
	}
	for _, p := range spec.Prompts {
		add(p, memberPrompt)
	}
	for _, p := range spec.Skills {
		add(p, memberSkill)
	}
}

// walkRoot checks agent itself without following a link, then walks it. It
// reports false when there is nothing more to check.
func (l *loader) walkRoot() bool {
	info, err := fs.Lstat(l.fsys, agentDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true
	case err != nil:
		l.c.errorf(agentDir, 0, RuleRead, "the folder cannot be read")
		return false
	case info.Mode()&fs.ModeSymlink != 0:
		l.c.errorf(agentDir, 0, RuleSymlink, "a symbolic link; a pack holds no links")
		return false
	case !info.IsDir():
		l.c.errorf(agentDir, 0, RuleFileType, "must be a folder")
		return false
	}
	return l.walk(agentDir, false)
}

// walk lists one folder in batches, stopping at MaxEntries entries in all,
// and then the folders on the way to declared paths. Inside a declared skill
// folder, an entry that is not on the way to a declared path is left to the
// skill rules. It reports false when the entry bound stopped it.
func (l *loader) walk(dir string, inSkill bool) bool {
	next, ok := l.list(dir, inSkill)
	if !ok {
		return false
	}
	for _, sub := range next {
		if !l.walk(sub, inSkill || l.declared[sub] == memberSkill) {
			return false
		}
	}
	return true
}

func (l *loader) list(dir string, inSkill bool) ([]string, bool) {
	file, err := l.fsys.Open(dir)
	if err != nil {
		l.c.errorf(shownPath(dir), 0, RuleRead, "the folder cannot be opened")
		return nil, true
	}
	defer file.Close()
	folder, ok := file.(fs.ReadDirFile)
	if !ok {
		l.c.errorf(shownPath(dir), 0, RuleRead, "the folder cannot be listed")
		return nil, true
	}
	var next []string
	for {
		entries, readErr := folder.ReadDir(readDirBatch)
		for _, entry := range entries {
			l.entries++
			if l.entries > MaxEntries {
				l.c.errorf(agentDir, 0, RuleTooManyEntries, "the folder holds more than %d entries", MaxEntries)
				return nil, false
			}
			if l.entry(path.Join(dir, entry.Name()), entry, inSkill) {
				next = append(next, path.Join(dir, entry.Name()))
			}
		}
		if errors.Is(readErr, io.EOF) || (readErr == nil && len(entries) == 0) {
			return next, true
		}
		if readErr != nil {
			l.c.errorf(shownPath(dir), 0, RuleRead, "the folder cannot be listed")
			return next, true
		}
	}
}

// entry classifies one listed entry and reports whether the walk lists it.
func (l *loader) entry(name string, entry fs.DirEntry, inSkill bool) bool {
	mode := entry.Type()
	m := l.declared[name]
	switch {
	case mode&fs.ModeSymlink != 0:
		l.c.errorf(shownPath(name), 0, RuleSymlink, "a symbolic link; a pack holds no links")
		l.refused[name] = true
		return false
	case m == memberInstructions || m == memberPrompt:
		info, err := entry.Info()
		if !mode.IsRegular() || err != nil || !info.Mode().IsRegular() {
			l.c.errorf(name, 0, RuleFileType, "must be a regular file")
			l.refused[name] = true
			return false
		}
		l.found[name] = info.Size()
		return false
	case m == memberSkill:
		if !mode.IsDir() {
			l.c.errorf(name, 0, RuleFileType, "must be a folder")
			l.refused[name] = true
			return false
		}
		l.found[name] = 0
		return l.ancestors[name]
	case l.ancestors[name] && mode.IsDir():
		return true
	case inSkill:
		return false
	}
	l.c.errorf(shownPath(name), 0, RuleUndeclared, "the manifest does not declare this path")
	return false
}

// read opens a declared file and reads at most limit bytes of it. A file
// whose size passes limit is not read, and one that grows past it is cut and
// refused.
func (l *loader) read(name string, limit int) ([]byte, bool) {
	if l.found[name] > int64(limit) {
		l.c.errorf(name, 0, RuleFileSize, "the file must be at most %d bytes", limit)
		return nil, false
	}
	file, err := l.fsys.Open(name)
	if err != nil {
		l.c.errorf(name, 0, RuleRead, "the file cannot be opened")
		return nil, false
	}
	defer file.Close()
	info, err := file.Stat()
	switch {
	case err != nil:
		l.c.errorf(name, 0, RuleRead, "the file cannot be read")
		return nil, false
	case !info.Mode().IsRegular():
		l.c.errorf(name, 0, RuleFileType, "must be a regular file")
		return nil, false
	case info.Size() > int64(limit):
		l.c.errorf(name, 0, RuleFileSize, "the file must be at most %d bytes", limit)
		return nil, false
	}
	data := bytes.NewBuffer(make([]byte, 0, max(info.Size(), 0)+1))
	if _, err = data.ReadFrom(io.LimitReader(file, int64(limit)+1)); err != nil {
		l.c.errorf(name, 0, RuleRead, "the file cannot be read")
		return nil, false
	}
	if data.Len() > limit {
		l.c.errorf(name, 0, RuleFileSize, "the file must be at most %d bytes", limit)
		return nil, false
	}
	l.readBytes += data.Len()
	if l.readBytes > MaxFolderBytes {
		l.c.errorf(agentDir, 0, RuleFolderSize, "the files of the pack must be at most %d bytes together",
			MaxFolderBytes)
		return nil, false
	}
	return data.Bytes(), true
}

func (l *loader) loadInstructions(file string) {
	data, ok := l.read(file, MaxInstructionsBytes)
	if !ok {
		return
	}
	text := string(data)
	if !checkText(&l.c, file, text) {
		return
	}
	if hasFrontMatter(text) {
		l.c.errorf(file, 1, RuleFrontMatter, "instructions take no front matter")
		return
	}
	checkHeadings(&l.c, file, text)
	l.pack.Instructions = text
}

// checkHeadings refuses a heading of level one or two, in either Markdown
// form: "#" and "##" lines, and a line of "=" or "-" under a paragraph line.
// A fenced code block holds no heading.
func checkHeadings(c *findings, file, text string) {
	const (
		maxIndent = 3
		// maxLevel is the deepest heading level refused.
		maxLevel = 2
	)
	open := ""
	paragraph := false
	for i, row := range strings.Split(text, "\n") {
		line := strings.TrimLeft(row, " ")
		indent := len(row) - len(line)
		switch {
		case open != "":
			if closesFence(line, open) && indent <= maxIndent {
				open = ""
			}
			paragraph = false
		case indent > maxIndent:
			// Indented code, or the next line of a paragraph.
		case fenceOf(line) != "":
			open = fenceOf(line)
			paragraph = false
		case atxLevel(line) > 0:
			if atxLevel(line) <= maxLevel {
				c.errorf(file, i+1, RuleHeading, "a heading above level 3; use ### or lower")
			}
			paragraph = false
		case paragraph && setextUnderline(line):
			c.errorf(file, i, RuleHeading, "a heading above level 3; use ### or lower")
			paragraph = false
		default:
			paragraph = strings.TrimSpace(line) != ""
		}
	}
}

// fenceOf returns the run of ` or ~ that opens a fenced code block, or "".
func fenceOf(line string) string {
	const minFence = 3
	if line == "" || (line[0] != '`' && line[0] != '~') {
		return ""
	}
	n := len(line) - len(strings.TrimLeft(line, line[:1]))
	if n < minFence {
		return ""
	}
	return line[:n]
}

func closesFence(line, open string) bool {
	run := len(line) - len(strings.TrimLeft(line, open[:1]))
	return run >= len(open) && strings.TrimSpace(line[run:]) == ""
}

// atxLevel returns the level of a "#" heading, or 0.
func atxLevel(line string) int {
	const maxLevel = 6
	n := len(line) - len(strings.TrimLeft(line, "#"))
	if n == 0 || n > maxLevel {
		return 0
	}
	if n < len(line) && line[n] != ' ' && line[n] != '\t' {
		return 0
	}
	return n
}

func setextUnderline(line string) bool {
	trimmed := strings.TrimRight(line, " \t")
	if trimmed == "" {
		return false
	}
	return strings.Trim(trimmed, "=") == "" || strings.Trim(trimmed, "-") == ""
}
