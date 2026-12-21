package agent

import (
	"io/fs"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/manifestschema"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// skillKeys is the key table of a SKILL.md's front matter: the loader walks
// the front matter against it and schema/agent/v1.json is generated from it.
//
//nolint:gochecknoglobals // Derived once, read-only.
var skillKeys = sync.OnceValue(func() *manifestschema.Table {
	return manifestschema.NewTable(reflect.TypeFor[Skill]())
})

const (
	skillFileName   = "SKILL.md"
	referencesDir   = "references"
	evalsDir        = "evals"
	referenceSuffix = ".md"
	citationOpen    = "[["
	citationClose   = "]]"
	keyName         = "name"
	keyDescription  = "description"
	skillsPrefix    = agentDir + "/skills/"
)

// skillOf returns the skill folder that holds a bundle path under
// agent/skills/.
func skillOf(name string) string {
	folder, _, _ := strings.Cut(strings.TrimPrefix(name, skillsPrefix), "/")
	return skillsPrefix + folder
}

// plainFileName reports whether name is a file or folder name of letters,
// digits, ".", "_" and "-" that does not start with ".": no hidden file, no
// white space, nothing a path, a URI or a template would read.
func plainFileName(name string) bool {
	if name == "" || name[0] == '.' {
		return false
	}
	for i := range len(name) {
		if c := name[i]; c != '.' && c != '_' && c != '-' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
			(c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// MCPLocalName returns the local name a skill folder is served under: its
// name with every hyphen written as an underscore. skillFolder is a folder
// name or a bundle path.
func MCPLocalName(skillFolder string) string {
	return strings.ReplaceAll(path.Base(skillFolder), "-", "_")
}

// validSkillFolder reports whether name is a content name, or one with
// hyphens for some of its underscores.
func validSkillFolder(name string) bool {
	for i := range len(name) {
		if c := name[i]; c != '-' && c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return ident.ValidContentName(MCPLocalName(name))
}

// checkSkillFolders refuses a skill folder whose name is not a skill name,
// and the later of two folders that are served under the same name. Neither
// is read; each is listed only so that its files count against
// MaxFolderBytes.
func (l *loader) checkSkillFolders(skills []string) {
	l.skipped = make(map[string]bool, len(skills))
	served := make(map[string]bool, len(skills))
	for _, p := range skills {
		name := path.Base(p)
		switch {
		case !validSkillFolder(name):
			l.c.errorf(p, 0, RuleSkillFolder, "a skill folder name must match %s, with hyphens allowed for "+
				"underscores", ident.ContentNamePattern)
			l.skipped[p] = true
		case served[MCPLocalName(name)]:
			l.c.errorf(p, 0, RuleSkillFolder, "two skill folders have the same name once hyphens are written "+
				"as underscores")
			l.skipped[p] = true
		default:
			served[MCPLocalName(name)] = true
		}
	}
}

// skillEntry classifies an entry of a skill folder: SKILL.md, and the
// references and evals folders, which the walk lists. Anything else is
// undeclared.
func (l *loader) skillEntry(name string, entry fs.DirEntry, info fs.FileInfo) (folderKind, bool) {
	switch path.Base(name) {
	case skillFileName:
		l.regular(name, info)
		return folderPlain, false
	case referencesDir, evalsDir:
		if !entry.IsDir() {
			l.c.errorf(name, 0, RuleFileType, "must be a folder")
			return folderPlain, false
		}
		if path.Base(name) == referencesDir {
			return folderReferences, true
		}
		return folderEvals, true
	}
	return l.undeclared(name, entry.Type())
}

// referenceEntry records a reference file: a regular file whose name ends in
// .md (see plainFileName). A folder holding more than MaxReferences of them is
// refused, and none of them is read.
func (l *loader) referenceEntry(name string, entry fs.DirEntry, info fs.FileInfo) (folderKind, bool) {
	skill := skillOf(name)
	stem, isMarkdown := strings.CutSuffix(path.Base(name), referenceSuffix)
	switch {
	case !isMarkdown || stem == "" || !plainFileName(stem) || info == nil:
		l.c.errorf(name, 0, RuleReference, "a reference must be a file of letters, digits, ., _ and - "+
			"ending in %s", referenceSuffix)
		return folderUndeclared, entry.IsDir()
	case l.tooManyReferences[skill]:
		return folderPlain, false
	case len(l.references[skill]) == MaxReferences:
		l.c.errorf(path.Dir(name), 0, RuleReference, "a skill has at most %d references", MaxReferences)
		l.tooManyReferences[skill] = true
		for _, ref := range l.references[skill] {
			delete(l.found, ref)
		}
		delete(l.references, skill)
		return folderPlain, false
	}
	if l.regular(name, info) {
		l.references[skill] = append(l.references[skill], name)
	}
	return folderPlain, false
}

// evalsEntry records evals.json, which the loader reads, and every other
// regular file of the evals folder and the folders in it: the files
// evals.json may name. One that it does not name is undeclared.
func (l *loader) evalsEntry(name string, entry fs.DirEntry, info fs.FileInfo) (folderKind, bool) {
	skill := skillOf(name)
	switch {
	case entry.IsDir():
		return folderEvals, true
	case name == path.Join(skill, evalsDir, evalsFileName):
		l.regular(name, info)
	case info != nil:
		if l.evalFiles[skill] == nil {
			l.evalFiles[skill] = map[string]fs.FileInfo{}
		}
		l.evalFiles[skill][name] = info
	default:
		l.c.errorf(name, 0, RuleFileType, "must be a regular file")
	}
	return folderPlain, false
}

// skillReader decodes one SKILL.md's front matter.
type skillReader struct {
	fieldReader
	// useLines holds the line of each use key; usesOK is false when the uses
	// could not be read, and the body's citations cannot be checked.
	useLines map[string]int
	usesOK   bool
}

// loadSkill reads one skill folder: SKILL.md, its references and its evals.
// The references and evals are checked even when SKILL.md is refused.
func (l *loader) loadSkill(folder string) {
	skill, ok := l.loadSkillFile(folder)
	skill.References = l.loadReferences(folder)
	skill.Evals = l.loadEvals(folder)
	if ok {
		l.pack.Skills = append(l.pack.Skills, skill)
	}
}

func (l *loader) loadSkillFile(folder string) (Skill, bool) {
	file := path.Join(folder, skillFileName)
	if _, ok := l.found[file]; !ok {
		return Skill{}, false
	}
	data, ok := l.read(file, MaxSkillFileBytes)
	if !ok {
		return Skill{}, false
	}
	text := string(data)
	if !checkText(&l.c, file, text) {
		return Skill{}, false
	}
	fm, ok := splitFrontMatter(&l.c, file, text)
	if !ok {
		return Skill{}, false
	}
	root, ok := parseFrontMatter(&l.c, file, fm, skillKeys())
	if !ok {
		return Skill{}, false
	}
	r := skillReader{fieldReader: fieldReader{c: &l.c, file: file}, useLines: map[string]int{}, usesOK: true}
	skill := r.decode(root, path.Base(folder))
	if len(fm.body) > MaxSkillBodyBytes {
		l.c.errorf(file, fm.bodyLine, RuleBodySize, "the body must be at most %d bytes", MaxSkillBodyBytes)
		return Skill{}, false
	}
	r.steps(fm.body, fm.bodyLine)
	if r.usesOK {
		r.citations(fm.body, fm.bodyLine)
	}
	skill.Folder = folder
	skill.Body = fm.body
	skill.SHA256 = digest(data)
	return skill, true
}

func (r *skillReader) decode(root *yaml.Node, folderName string) Skill {
	var skill Skill
	lines := map[string]int{}
	for i := 0; i+1 < len(root.Content); i += pairSize {
		key, value := root.Content[i], root.Content[i+1]
		line := fileLine(key.Line)
		lines[key.Value] = line
		switch key.Value {
		case keyName:
			skill.Name = r.text(value, line, RuleName, keyName)
		case "title":
			skill.Title = r.text(value, line, RuleTitle, "title")
		case keyDescription:
			skill.Description = r.text(value, line, RuleDescription, keyDescription)
		case "applies_to":
			skill.AppliesTo = r.types(value, line, RuleAppliesTo, "applies_to", MaxAppliesTo)
		case "signals":
			skill.Signals = r.signals(value, line)
		case "uses":
			skill.Uses = r.uses(value, line)
		}
	}
	switch line := lines[keyName]; {
	case line == 0:
		r.c.errorf(r.file, 1, RuleName, "the front matter needs a name")
	case skill.Name != folderName:
		r.c.errorf(r.file, line, RuleName, "name must equal the name of the skill folder")
	}
	r.checkTitle(skill.Title, lines["title"])
	r.checkDescription(skill.Description, lines[keyDescription])
	return skill
}

// signals checks the length of the list before it reads an entry.
func (r *skillReader) signals(value *yaml.Node, line int) []string {
	if value.Kind != yaml.SequenceNode {
		r.c.errorf(r.file, line, RuleSignals, "signals must be a list")
		return nil
	}
	if len(value.Content) > MaxSignals {
		r.c.errorf(r.file, line, RuleSignals, "a skill has at most %d signals", MaxSignals)
		return nil
	}
	signals := make([]string, 0, len(value.Content))
	for _, item := range value.Content {
		itemLine := fileLine(item.Line)
		signal, ok := stringValue(item)
		if ok && !checkValue(r.c, r.file, itemLine, signal) {
			continue
		}
		if !ok || len(signal) > MaxSignalChars || !signalWord(signal) {
			r.c.errorf(r.file, itemLine, RuleSignals, "a signal must be a word of at most %d characters: a letter, "+
				"then letters, digits, ., _ and -", MaxSignalChars)
			continue
		}
		signals = append(signals, signal)
	}
	return signals
}

// signalWord reports whether s is a health reason or a problem kind as an
// identifier: a letter, then letters, digits, ".", "_" and "-", such as
// CrashLoopBackOff or image_pull.failed.
func signalWord(s string) bool {
	if s == "" || !isLetter(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !isLetter(c) && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// steps requires a numbered list in the body, outside fenced code: a line
// that starts with a number and a "." or ")".
func (r *skillReader) steps(body string, bodyLine int) {
	const maxIndent = 3
	open := ""
	for row := range strings.SplitSeq(body, "\n") {
		line := strings.TrimLeft(row, " ")
		switch {
		case len(row)-len(line) > maxIndent:
		case open != "":
			if closesFence(line, open) {
				open = ""
			}
		case fenceOf(line) != "":
			open = fenceOf(line)
		case numberedStep(line):
			return
		}
	}
	r.c.errorf(r.file, bodyLine, RuleSteps, "the body must give numbered steps, such as 1. on a line")
}

// numberedStep reports whether line starts an ordered list item: 1 to 9
// digits, a "." or ")", then a space, a tab or the end of the line.
func numberedStep(line string) bool {
	const maxDigits = 9
	digits := len(line) - len(strings.TrimLeft(line, "0123456789"))
	if digits == 0 || digits > maxDigits || digits == len(line) || (line[digits] != '.' && line[digits] != ')') {
		return false
	}
	rest := line[digits+1:]
	return rest == "" || rest[0] == ' ' || rest[0] == '\t'
}

// citations allows [[key]] for a use key and nothing else, and warns of a
// use the body never cites. Nothing is rendered.
func (r *skillReader) citations(body string, bodyLine int) {
	cited := make(map[string]bool, len(r.useLines))
	line, counted := bodyLine, 0
	for offset := 0; ; {
		at := strings.Index(body[offset:], citationOpen)
		if at < 0 {
			break
		}
		at += offset
		line += strings.Count(body[counted:at], "\n")
		counted = at
		inner := body[at+len(citationOpen):]
		end := strings.Index(inner, citationClose)
		if end < 0 {
			r.c.errorf(r.file, line, RuleCitation, "a %s has no %s", citationOpen, citationClose)
			break
		}
		if key := inner[:end]; r.useLines[key] != 0 {
			cited[key] = true
		} else {
			r.c.errorf(r.file, line, RuleCitation, "only [[key]] citations are allowed, naming a use of the skill")
		}
		offset = at + len(citationOpen) + end + len(citationClose)
	}
	keys := make([]string, 0, len(r.useLines))
	for key := range r.useLines {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if !cited[key] {
			r.c.warnf(r.file, r.useLines[key], RuleUnusedUse, "the body never cites a use")
		}
	}
}

// loadReferences reads each reference of a skill, by name, and keeps its
// name and size. A reference takes no front matter.
func (l *loader) loadReferences(folder string) []Reference {
	names := l.references[folder]
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	refs := make([]Reference, 0, len(names))
	for _, name := range names {
		data, ok := l.read(name, MaxReferenceBytes)
		if !ok {
			continue
		}
		text := string(data)
		if !checkText(&l.c, name, text) {
			continue
		}
		if hasFrontMatter(text) {
			l.c.errorf(name, 1, RuleFrontMatter, "a reference takes no front matter")
			continue
		}
		refs = append(refs, Reference{Name: path.Base(name), File: name, Size: int64(len(data)), SHA256: digest(data)})
	}
	return refs
}
