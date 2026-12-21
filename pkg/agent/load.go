package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

const (
	agentDir     = config.AgentDir
	bundleRoot   = "."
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

// folderKind says which rules classify the entries of a listed folder.
type folderKind int

const (
	// folderPlain is agent/ or a folder on the way to a declared path.
	folderPlain folderKind = iota
	// folderSkill is a declared skill folder.
	folderSkill
	// folderReferences is the references folder of a skill.
	folderReferences
	// folderEvals is the evals folder of a skill, or a folder in it.
	folderEvals
	// folderUndeclared is a folder already reported; it is listed only so
	// that the sizes of its files count against MaxFolderBytes.
	folderUndeclared
)

// toList is a folder the walk lists next.
type toList struct {
	dir  string
	kind folderKind
}

type loader struct {
	fsys fs.FS
	c    findings
	pack Pack
	// declared maps each declared path to its member, and ancestors holds the
	// folders on the way to them, which the walk lists.
	declared  map[string]member
	ancestors map[string]bool
	// found holds what the listing said of each declared file it found as a
	// regular file, and nil for each declared skill folder it found; refused
	// holds the declared paths the walk already reported.
	found   map[string]fs.FileInfo
	refused map[string]bool
	// agentRefused says that agent itself is a link or not a folder.
	agentRefused bool
	// skipped holds the skill folders refused by name, which are neither
	// listed nor read.
	skipped map[string]bool
	// references holds the reference files listed in each skill folder, and
	// tooManyReferences the skill folders that list more than MaxReferences.
	references        map[string][]string
	tooManyReferences map[string]bool
	// evalFiles holds, for each skill folder, the regular files listed in its
	// evals folder other than evals.json: the files evals.json may name.
	evalFiles map[string]map[string]fs.FileInfo
	entries   int
	// listedBytes is the size of every regular file listed under agent/,
	// read or not; readBytes is what was read.
	listedBytes int64
	readBytes   int
}

// Load reads the agent pack that spec declares from fsys, the plugin bundle
// root. It returns the pack, or the zero Pack and the findings when any
// finding is an error. Findings are sorted by file, then line, then rule.
//
// Load checks spec and pluginID before it opens anything. It lists the bundle
// root, the folders under agent/ on the way to the declared paths, each
// declared skill folder and its references and evals folders, and learns from
// each listed entry's type whether it is a symbolic link, so it needs no
// Lstat: it refuses a link, an entry the manifest does not declare and a
// missing path. It opens a file only when it is declared, or is the SKILL.md,
// a reference or the evals/evals.json of a declared skill, when its listed
// size is within the file's bound and when the listed sizes of all the files
// it reads are within MaxFolderBytes. It checks the opened file again: a
// regular file, the file it listed (for the os package's files), one name
// only (on Unix), within the bound. It reads at most the bound, and at most
// what is left of MaxFolderBytes, whatever the file says its size is: a pack
// of exactly MaxFolderBytes loads, and one byte more is refused.
//
// Load is as strict as the directory entries of fsys: an fs.FS that reports a
// link as the file it leads to hides the link. For a folder on disk, use
// LoadDir.
func Load(fsys fs.FS, spec config.AgentSpec, pluginID string) (Pack, []Finding) {
	l := loader{fsys: fsys}
	l.load(spec, pluginID)
	found := l.c.sorted()
	if HasErrors(found) {
		return Pack{}, found
	}
	return l.pack, found
}

// LoadDir loads the agent pack of the plugin in the folder dir, through an
// os.Root opened at dir: no path, link or file swapped in while it reads can
// lead outside dir. It is the way to load a pack from disk.
//
// dir must be a trusted, already resolved path, such as the host's folder of
// installed plugins joined with the plugin id: os.OpenRoot follows links in
// it. LoadDir refuses a dir whose last component is a link.
//
// Every file is opened without blocking (O_NONBLOCK on Unix), so a pipe or a
// device swapped in for a declared file is refused by the regular-file check
// instead of holding the load. Windows has no pipe in a folder, and os.Root
// does not open its reserved device names.
func LoadDir(dir string, spec config.AgentSpec, pluginID string) (Pack, []Finding) {
	var c findings
	info, err := os.Lstat(dir)
	switch {
	case err != nil:
		c.errorf(bundleRoot, 0, RuleRead, "the plugin folder cannot be opened")
	case info.Mode()&fs.ModeSymlink != 0:
		c.errorf(bundleRoot, 0, RuleSymlink, "the plugin folder is a symbolic link; pass the resolved folder")
	case !info.IsDir():
		c.errorf(bundleRoot, 0, RuleFileType, "the plugin folder must be a folder")
	}
	if len(c.list) > 0 {
		return Pack{}, c.sorted()
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		c.errorf(bundleRoot, 0, RuleRead, "the plugin folder cannot be opened")
		return Pack{}, c.sorted()
	}
	defer root.Close()
	return Load(rootFS{root: root}, spec, pluginID)
}

// rootFS opens every name through an os.Root, read-only and without blocking.
type rootFS struct{ root *os.Root }

func (r rootFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return r.root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|openFlags, 0)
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
	l.checkSkillFolders(spec.Skills)
	if !l.walk(toList{dir: bundleRoot}) || l.agentRefused {
		return
	}
	for p, m := range l.declared {
		_, ok := l.found[p]
		if !ok && !l.refused[p] {
			l.c.errorf(p, 0, RuleMissing, "the manifest declares this path and the bundle does not have it")
		}
		file := path.Join(p, skillFileName)
		if _, has := l.found[file]; m == memberSkill && ok && !l.skipped[p] && !has && !l.refused[file] {
			l.c.errorf(file, 0, RuleMissing, "a skill folder must hold %s", skillFileName)
		}
	}
	if l.listedBytes > MaxFolderBytes {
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
	for _, p := range spec.Skills {
		if _, ok := l.found[p]; ok && !l.skipped[p] {
			l.loadSkill(p)
		}
	}
}

func (l *loader) declare(spec config.AgentSpec) {
	l.declared = make(map[string]member, len(spec.Prompts)+len(spec.Skills)+1)
	l.ancestors = map[string]bool{agentDir: true}
	l.found = map[string]fs.FileInfo{}
	l.refused = map[string]bool{}
	l.references = map[string][]string{}
	l.tooManyReferences = map[string]bool{}
	l.evalFiles = map[string]map[string]fs.FileInfo{}
	add := func(p string, m member) {
		l.declared[p] = m
		for dir := path.Dir(p); dir != agentDir && dir != bundleRoot; dir = path.Dir(dir) {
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

// walk lists one folder in batches, stopping at MaxEntries entries in all,
// and then the folders the entries' rules list: the folders on the way to
// declared paths, the declared skill folders, and their references and evals
// folders. It starts at the bundle root, where only agent is looked at. It
// reports false when the entry bound stopped it.
func (l *loader) walk(folder toList) bool {
	next, ok := l.list(folder)
	if !ok {
		return false
	}
	for _, sub := range next {
		if !l.walk(sub) {
			return false
		}
	}
	return true
}

func (l *loader) list(folder toList) ([]toList, bool) {
	dir := folder.dir
	file, err := l.fsys.Open(dir)
	if err != nil {
		l.c.errorf(dir, 0, RuleRead, "the folder cannot be opened")
		return nil, true
	}
	defer file.Close()
	folderFile, ok := file.(fs.ReadDirFile)
	if !ok {
		l.c.errorf(dir, 0, RuleRead, "the folder cannot be listed")
		return nil, true
	}
	var next []toList
	for {
		entries, readErr := folderFile.ReadDir(readDirBatch)
		for _, entry := range entries {
			l.entries++
			if l.entries > MaxEntries {
				l.c.errorf(dir, 0, RuleTooManyEntries, "the folder holds more than %d entries", MaxEntries)
				return nil, false
			}
			name := path.Join(dir, entry.Name())
			info := l.count(dir, entry)
			if kind, walk := l.entry(name, entry, info, folder.kind); walk {
				next = append(next, toList{dir: name, kind: kind})
			}
		}
		if errors.Is(readErr, io.EOF) || (readErr == nil && len(entries) == 0) {
			return next, true
		}
		if readErr != nil {
			l.c.errorf(dir, 0, RuleRead, "the folder cannot be listed")
			return next, true
		}
	}
}

// count adds the size of a regular file listed under agent/ to listedBytes,
// and returns what its listing says of it, or nil.
func (l *loader) count(dir string, entry fs.DirEntry) fs.FileInfo {
	if dir == bundleRoot || !entry.Type().IsRegular() {
		return nil
	}
	info, err := entry.Info()
	if err != nil {
		return nil
	}
	l.listedBytes += info.Size()
	return info
}

// entry classifies one listed entry. info is what the listing says of a
// regular file, or nil. It reports whether the walk lists the entry, and by
// which rules.
func (l *loader) entry(name string, entry fs.DirEntry, info fs.FileInfo, in folderKind) (folderKind, bool) {
	mode := entry.Type()
	m := l.declared[name]
	switch {
	case path.Dir(name) == bundleRoot && name != agentDir:
		// The rest of the bundle is not the pack's.
		return folderPlain, false
	case in == folderUndeclared:
		return folderUndeclared, mode.IsDir()
	case name == agentDir && (mode&fs.ModeSymlink != 0 || !mode.IsDir()):
		l.agentRefused = true
		if mode&fs.ModeSymlink != 0 {
			l.c.errorf(name, 0, RuleSymlink, "a symbolic link; a pack holds no links")
		} else {
			l.c.errorf(name, 0, RuleFileType, "must be a folder")
		}
		return folderPlain, false
	case mode&fs.ModeSymlink != 0:
		l.c.errorf(name, 0, RuleSymlink, "a symbolic link; a pack holds no links")
		l.refused[name] = true
		return folderPlain, false
	case in == folderSkill:
		return l.skillEntry(name, entry, info)
	case in == folderReferences:
		return l.referenceEntry(name, entry, info)
	case in == folderEvals:
		return l.evalsEntry(name, entry, info)
	case m == memberInstructions || m == memberPrompt:
		l.regular(name, info)
		return folderPlain, false
	case m == memberSkill:
		if !mode.IsDir() {
			l.c.errorf(name, 0, RuleFileType, "must be a folder")
			l.refused[name] = true
			return folderPlain, false
		}
		l.found[name] = nil
		if l.skipped[name] {
			return folderUndeclared, true
		}
		return folderSkill, true
	case l.ancestors[name] && mode.IsDir():
		return folderPlain, true
	}
	return l.undeclared(name, mode)
}

// undeclared reports a path the pack may not hold. A folder is reported once
// and listed only to count its files.
func (l *loader) undeclared(name string, mode fs.FileMode) (folderKind, bool) {
	l.c.errorf(name, 0, RuleUndeclared, "the manifest does not declare this path")
	return folderUndeclared, mode.IsDir()
}

// regular records a file the loader reads, from what its listing says (info,
// nil when it is not a regular file), or refuses it.
func (l *loader) regular(name string, info fs.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() {
		l.c.errorf(name, 0, RuleFileType, "must be a regular file")
		l.refused[name] = true
		return false
	}
	l.found[name] = info
	return true
}

// read opens a declared file and reads at most limit bytes of it, and at most
// what is left of MaxFolderBytes; every byte read is charged to that bound,
// whether the read is kept or refused. A file whose listed or opened size
// passes limit is not read, and one that grows past it is cut and refused.
func (l *loader) read(name string, limit int) ([]byte, bool) {
	left := MaxFolderBytes - l.readBytes
	listed := l.found[name]
	switch {
	case left < 0:
		l.c.errorf(agentDir, 0, RuleFolderSize, "the files of the pack must be at most %d bytes together",
			MaxFolderBytes)
		return nil, false
	case listed.Size() > int64(limit):
		l.c.errorf(name, 0, RuleFileSize, "the file must be at most %d bytes", limit)
		return nil, false
	}
	file, err := l.fsys.Open(name)
	if err != nil {
		l.c.errorf(name, 0, RuleRead, "the file cannot be opened")
		return nil, false
	}
	defer file.Close()
	if !l.sameFile(name, file, listed, limit) {
		return nil, false
	}
	data := bytes.NewBuffer(make([]byte, 0, min(limit, left)+1))
	_, err = data.ReadFrom(io.LimitReader(file, int64(min(limit, left))+1))
	l.readBytes += data.Len()
	switch {
	case err != nil:
		l.c.errorf(name, 0, RuleRead, "the file cannot be read")
		return nil, false
	case data.Len() > limit:
		l.c.errorf(name, 0, RuleFileSize, "the file must be at most %d bytes", limit)
		return nil, false
	case data.Len() > left:
		l.c.errorf(agentDir, 0, RuleFolderSize, "the files of the pack must be at most %d bytes together",
			MaxFolderBytes)
		return nil, false
	}
	return data.Bytes(), true
}

// digest is the hex SHA-256 of bytes Load checked, so that a host reading a
// file again later can refuse bytes that are not the ones checked.
func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// sameFile checks the opened file before a byte of it is read: a regular
// file, with one name where the system reports it, within limit, and, for the
// os package's files, the file the walk listed, so that a file swapped for a
// link, a pipe or another file in between is refused.
func (l *loader) sameFile(name string, file fs.File, listed fs.FileInfo, limit int) bool {
	info, err := file.Stat()
	switch {
	case err != nil:
		l.c.errorf(name, 0, RuleRead, "the file cannot be read")
	case !info.Mode().IsRegular():
		l.c.errorf(name, 0, RuleFileType, "must be a regular file")
	case hardLinked(file, info):
		l.c.errorf(name, 0, RuleHardLink, "the file has another name; a pack holds no links")
	case os.SameFile(listed, listed) && !os.SameFile(listed, info):
		// os.SameFile knows only the os package's file infos.
		l.c.errorf(name, 0, RuleChanged, "the file changed between the listing and the read")
	case info.Size() > int64(limit):
		l.c.errorf(name, 0, RuleFileSize, "the file must be at most %d bytes", limit)
	default:
		return true
	}
	return false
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
