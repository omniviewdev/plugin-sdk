package agent

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const (
	evalsFileName = "evals.json"
	jsonSuffix    = ".json"
	// maxEvalIDDigits bounds the digits of a case id.
	maxEvalIDDigits = 9
	decimalBase     = 10
)

// Evals is a skill's evals/evals.json: cases an author runs to see whether the
// skill helps. The yaml keys name the JSON keys for the key table that
// schema/agent/v1.json is generated from; the file is strict JSON.
type Evals struct {
	// SkillName equals the name of the skill folder.
	SkillName string `json:"skill_name" yaml:"skill_name"`
	// Fixture is empty, or a path relative to the skill folder that names a
	// file in its evals folder or a folder in it, such as evals/fixture.json.
	Fixture string `json:"fixture,omitempty" yaml:"fixture,omitempty"`
	// Cases are the cases, at most MaxEvalCases.
	Cases []EvalCase `json:"evals" yaml:"evals"`
	// Inputs holds the text of each file the fixture and the cases name, by
	// the path they name it with. Each was read once, by the rules of every
	// file.
	Inputs map[string]string `json:"-" yaml:"-"`
	// File is the bundle path of evals.json.
	File string `json:"-" yaml:"-"`
}

// EvalCase is one case of evals.json.
type EvalCase struct {
	// ID is a whole number, unique in the file.
	ID int `json:"id" yaml:"id"`
	// Name is unique in the file, on one line, at most MaxEvalNameChars
	// characters.
	Name string `json:"name" yaml:"name"`
	// Prompt is what the person asks, at most MaxEvalTextBytes.
	Prompt string `json:"prompt" yaml:"prompt"`
	// ExpectedOutput describes a good answer, at most MaxEvalTextBytes.
	ExpectedOutput string `json:"expected_output,omitempty" yaml:"expected_output,omitempty"`
	// Assertions are what a grader checks in an answer: at least one, at
	// most MaxAssertions.
	Assertions []string `json:"assertions" yaml:"assertions"`
	// Files are paths relative to the skill folder that name files in its
	// evals folder or a folder in it, such as evals/inputs/widget.json.
	Files []string `json:"files,omitempty" yaml:"files,omitempty"`
}

// loadEvals reads a skill's evals/evals.json, when it has one, and then each
// file it names, once. Every other file of the evals folder is undeclared.
// When evals.json cannot be read, its finding stands for the files it may
// name.
func (l *loader) loadEvals(folder string) *Evals {
	file := path.Join(folder, evalsDir, evalsFileName)
	files := l.evalFiles[folder]
	if _, ok := l.found[file]; !ok {
		for name := range files {
			l.c.errorf(name, 0, RuleUndeclared, "no evals.json names this file")
		}
		return nil
	}
	data, ok := l.read(file, MaxEvalsBytes)
	if !ok {
		return nil
	}
	text := string(data)
	if !checkText(&l.c, file, text) {
		return nil
	}
	r := evalsReader{
		c:      &l.c,
		file:   file,
		dec:    json.NewDecoder(strings.NewReader(text)),
		lines:  newLineIndex(text),
		folder: folder,
		files:  files,
	}
	r.dec.UseNumber()
	evals, ok := r.read(path.Base(folder))
	if !ok {
		return nil
	}
	evals.File = file
	l.loadInputs(&r, evals)
	return evals
}

// loadInputs reads each listed file the fixture and the cases name, once, by
// the reader and the rules of every file, and refuses every other file of
// the evals folder.
func (l *loader) loadInputs(r *evalsReader, evals *Evals) {
	files := r.files
	named := make(map[string]bool, len(files))
	read := func(p string) {
		name := path.Join(r.folder, p)
		if named[name] || !r.evalsFile(p) {
			return
		}
		named[name] = true
		l.found[name] = files[name]
		data, ok := l.read(name, MaxEvalInputBytes)
		if !ok || !checkText(&l.c, name, string(data)) {
			return
		}
		if strings.HasSuffix(p, jsonSuffix) && !checkJSONText(&l.c, name, string(data)) {
			return
		}
		if evals.Inputs == nil {
			evals.Inputs = make(map[string]string, len(files))
		}
		evals.Inputs[p] = string(data)
	}
	read(evals.Fixture)
	for _, c := range evals.Cases {
		for _, p := range c.Files {
			read(p)
		}
	}
	for name := range files {
		if !named[name] {
			l.c.errorf(name, 0, RuleUndeclared, "evals.json does not name this file")
		}
	}
}

// checkJSONText reads a JSON input as tokens and checks every string, keys
// included, by the text rules at its line: escapes write what the file does
// not hold. The file is bounded before it is read, so every token is. It
// reports whether the file is one JSON value that breaks no rule.
func checkJSONText(c *findings, file, text string) bool {
	lines := newLineIndex(text)
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	lineAt := func() int { return lines.line(max(int(dec.InputOffset())-1, 0)) }
	notJSON := func(err error) bool {
		line := lineAt()
		var syntax *json.SyntaxError
		switch {
		case errors.As(err, &syntax):
			line = lines.line(max(int(syntax.Offset)-1, 0))
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			line = lines.line(len(text))
		}
		c.errorf(file, line, RuleEvals, "a .json file that evals.json names must hold one JSON value")
		return false
	}
	clean, depth := true, 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return notJSON(err)
		}
		switch tok := tok.(type) {
		case string:
			clean = checkValue(c, file, lineAt(), tok) && clean
		case json.Delim:
			if tok == '{' || tok == '[' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			break
		}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		c.errorf(file, lineAt(), RuleEvals, "a .json file that evals.json names must hold one JSON value")
		return false
	}
	return clean
}

// evalsReader reads evals.json as a stream of JSON tokens, so that every key
// is known, once, with its type and line, and a list is cut at its bound
// before an entry past it is kept. A string is at most the size of the file,
// which is bounded before it is read. The first value of the wrong type ends
// the read. No finding quotes the file.
type evalsReader struct {
	c      *findings
	file   string
	dec    *json.Decoder
	lines  lineIndex
	folder string
	// files holds the regular files of the skill's evals folder and the
	// folders in it, by bundle path.
	files map[string]fs.FileInfo
	// caseLines holds the lines of each case read.
	caseLines []caseLines
}

// errEvalsShape ends a read; its finding is already reported.
var errEvalsShape = errors.New("evals.json does not have the evals shape")

// line is the line of the last token read.
func (r *evalsReader) line() int {
	return r.lines.line(max(int(r.dec.InputOffset())-1, 0))
}

// token reads the next token, and reports a syntax error at its line.
func (r *evalsReader) token() (json.Token, error) {
	tok, err := r.dec.Token()
	if err != nil {
		line := r.line()
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			line = r.lines.line(max(int(syntax.Offset)-1, 0))
		}
		r.c.errorf(r.file, line, RuleEvals, "evals.json is not valid JSON")
		return nil, errEvalsShape
	}
	return tok, nil
}

func (r *evalsReader) delim(want json.Delim, what string) error {
	tok, err := r.token()
	if err != nil {
		return err
	}
	if tok != want {
		shape := "a list"
		if want == '{' || want == '}' {
			shape = "an object"
		}
		r.c.errorf(r.file, r.line(), RuleEvals, "%s must be %s", what, shape)
		return errEvalsShape
	}
	return nil
}

// object reads the members of an object whose "{" is read, one key at a time:
// a key that is unknown or repeated ends the read.
func (r *evalsReader) object(keys []string, member func(key string, line int) error) error {
	seen := make(map[string]bool, len(keys))
	for r.dec.More() {
		tok, err := r.token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		line := r.line()
		switch {
		case !containsString(keys, key):
			r.c.errorf(r.file, line, RuleUnknownKey, "a key that the evals format does not have")
			return errEvalsShape
		case seen[key]:
			r.c.errorf(r.file, line, RuleEvals, "a key is repeated")
			return errEvalsShape
		}
		seen[key] = true
		if err = member(key, line); err != nil {
			return err
		}
	}
	return r.delim('}', "an object")
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// text reads a string, and checks it by the rules of every file: escapes
// write characters the file does not hold.
func (r *evalsReader) text(line int, key string) (string, error) {
	tok, err := r.token()
	if err != nil {
		return "", err
	}
	s, ok := tok.(string)
	if !ok {
		r.c.errorf(r.file, line, RuleEvals, "%s must be a string", key)
		return "", errEvalsShape
	}
	checkValue(r.c, r.file, r.line(), s)
	return s, nil
}

// list reads a list of strings and stops at the first entry past limit.
func (r *evalsReader) list(line int, key string, limit int) ([]string, error) {
	if err := r.delim('[', key); err != nil {
		return nil, err
	}
	var out []string
	for r.dec.More() {
		if len(out) == limit {
			r.c.errorf(r.file, line, RuleEvals, "%s holds at most %d entries", key, limit)
			return nil, errEvalsShape
		}
		s, err := r.text(line, key)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, r.delim(']', key)
}

func (r *evalsReader) read(skillName string) (*Evals, bool) {
	var evals Evals
	lines := map[string]int{}
	err := r.delim('{', "evals.json")
	if err == nil {
		err = r.object([]string{"skill_name", "fixture", "evals"}, func(key string, line int) error {
			var memberErr error
			lines[key] = line
			switch key {
			case "skill_name":
				evals.SkillName, memberErr = r.text(line, key)
			case "fixture":
				evals.Fixture, memberErr = r.text(line, key)
			default:
				evals.Cases, memberErr = r.cases(line)
			}
			return memberErr
		})
	}
	if err == nil {
		if _, tokErr := r.dec.Token(); !errors.Is(tokErr, io.EOF) {
			r.c.errorf(r.file, r.line(), RuleEvals, "evals.json must hold one object and nothing after it")
			err = errEvalsShape
		}
	}
	if err != nil {
		return nil, false
	}
	if evals.SkillName != skillName {
		r.c.errorf(r.file, lineOr(lines["skill_name"]), RuleEvals, "skill_name must equal the name of the skill folder")
	}
	if lines["fixture"] != 0 && !r.evalsFile(evals.Fixture) {
		r.c.errorf(r.file, lines["fixture"], RuleEvals, "fixture must name a file in the skill's %s folder",
			evalsDir)
	}
	if len(evals.Cases) == 0 {
		r.c.errorf(r.file, lineOr(lines["evals"]), RuleEvals, "evals must hold at least one case")
	}
	r.checkCases(evals.Cases)
	return &evals, true
}

// caseLines holds the line of each key of a case, and of its "{".
type caseLines map[string]int

func (r *evalsReader) cases(line int) ([]EvalCase, error) {
	if err := r.delim('[', "evals"); err != nil {
		return nil, err
	}
	var cases []EvalCase
	var all []caseLines
	for r.dec.More() {
		if len(cases) == MaxEvalCases {
			r.c.errorf(r.file, line, RuleEvals, "evals holds at most %d cases", MaxEvalCases)
			return nil, errEvalsShape
		}
		if err := r.delim('{', "a case"); err != nil {
			return nil, err
		}
		var c EvalCase
		lines := caseLines{"{": r.line()}
		keys := []string{"id", keyName, "prompt", "expected_output", "assertions", "files"}
		err := r.object(keys, func(key string, keyLine int) error {
			var memberErr error
			lines[key] = keyLine
			switch key {
			case "id":
				c.ID, memberErr = r.id(keyLine)
			case keyName:
				c.Name, memberErr = r.text(keyLine, key)
			case "prompt":
				c.Prompt, memberErr = r.text(keyLine, key)
			case "expected_output":
				c.ExpectedOutput, memberErr = r.text(keyLine, key)
			case "assertions":
				c.Assertions, memberErr = r.list(keyLine, key, MaxAssertions)
			default:
				c.Files, memberErr = r.list(keyLine, key, MaxEvalFiles)
			}
			return memberErr
		})
		if err != nil {
			return nil, err
		}
		cases = append(cases, c)
		all = append(all, lines)
	}
	r.caseLines = all
	return cases, r.delim(']', "evals")
}

// checkCases checks what each case needs, the bounds of its text, that ids
// and names are unique, and that its files are in the evals folder.
func (r *evalsReader) checkCases(cases []EvalCase) {
	ids := make(map[int]bool, len(cases))
	names := make(map[string]bool, len(cases))
	for i, c := range cases {
		lines := r.caseLines[i]
		at := func(key string) int { return max(lines[key], lines["{"]) }
		switch {
		case lines["id"] == 0:
			r.c.errorf(r.file, at("id"), RuleEvals, "a case needs an id")
		case ids[c.ID]:
			r.c.errorf(r.file, at("id"), RuleEvals, "two cases have the same id")
		}
		ids[c.ID] = true
		switch {
		case c.Name == "" || strings.ContainsAny(c.Name, "\n\t") || utf8.RuneCountInString(c.Name) > MaxEvalNameChars:
			r.c.errorf(r.file, at(keyName), RuleEvals, "a case needs a name of 1 to %d characters on one line",
				MaxEvalNameChars)
		case names[c.Name]:
			r.c.errorf(r.file, at(keyName), RuleEvals, "two cases have the same name")
		}
		names[c.Name] = true
		r.checkCaseText(c, at)
	}
}

// checkCaseText checks the bounds of a case's text, its assertions and its
// files.
func (r *evalsReader) checkCaseText(c EvalCase, at func(key string) int) {
	if c.Prompt == "" || len(c.Prompt) > MaxEvalTextBytes {
		r.c.errorf(r.file, at("prompt"), RuleEvals, "a case needs a prompt of 1 to %d bytes", MaxEvalTextBytes)
	}
	if len(c.ExpectedOutput) > MaxEvalTextBytes {
		r.c.errorf(r.file, at("expected_output"), RuleEvals, "expected_output must be at most %d bytes",
			MaxEvalTextBytes)
	}
	if len(c.Assertions) == 0 {
		r.c.errorf(r.file, at("assertions"), RuleEvals, "a case needs at least one assertion")
	}
	for _, assertion := range c.Assertions {
		if assertion == "" || utf8.RuneCountInString(assertion) > MaxAssertionChars {
			r.c.errorf(r.file, at("assertions"), RuleEvals, "an assertion must be 1 to %d characters",
				MaxAssertionChars)
		}
	}
	for _, file := range c.Files {
		if !r.evalsFile(file) {
			r.c.errorf(r.file, at("files"), RuleEvals, "a file of a case must name a file in the skill's %s folder",
				evalsDir)
		}
	}
}

// evalsFile reports whether p, a path relative to the skill folder, names a
// regular file the walk listed in the skill's evals folder or a folder in it,
// other than evals.json: evals/ and names of letters, digits, ".", "_" and "-"
// that do not start with ".". Nothing is opened here.
func (r *evalsReader) evalsFile(p string) bool {
	rest, ok := strings.CutPrefix(p, evalsDir+"/")
	if !ok || len(p) > config.MaxAgentPathBytes || !fs.ValidPath(p) || rest == evalsFileName {
		return false
	}
	for part := range strings.SplitSeq(rest, "/") {
		if !plainFileName(part) {
			return false
		}
	}
	return r.files[path.Join(r.folder, p)] != nil
}

// id reads a whole number of at most maxEvalIDDigits digits.
func (r *evalsReader) id(line int) (int, error) {
	tok, err := r.token()
	if err != nil {
		return 0, err
	}
	number, ok := tok.(json.Number)
	digits := string(number)
	if !ok || digits == "" || len(digits) > maxEvalIDDigits || strings.Trim(digits, "0123456789") != "" {
		r.c.errorf(r.file, line, RuleEvals, "id must be a whole number of at most %d digits", maxEvalIDDigits)
		return 0, errEvalsShape
	}
	id := 0
	for i := range len(digits) {
		id = id*decimalBase + int(digits[i]-'0')
	}
	return id, nil
}
