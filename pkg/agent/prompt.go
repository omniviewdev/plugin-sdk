package agent

import (
	"path"
	"reflect"
	"strings"
	"sync"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/manifestschema"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// promptKeys is the key table of a prompt's front matter: the loader walks the
// front matter against it and schema/agent/v1.json is generated from it.
//
//nolint:gochecknoglobals // Derived once, read-only.
var promptKeys = sync.OnceValue(func() *manifestschema.Table {
	return manifestschema.NewTable(reflect.TypeFor[Prompt]())
})

const (
	placeholderOpen  = "{{"
	placeholderClose = "}}"
)

// fieldReader decodes the values of one file's front matter from its nodes,
// so that each finding has the line of its key.
type fieldReader struct {
	c    *findings
	file string
}

// promptReader decodes one prompt's front matter.
type promptReader struct {
	fieldReader
	// argLines holds the line of each argument's name; argsOK is false when
	// the arguments could not be read, and the body's placeholders cannot be
	// checked against them.
	argLines map[string]int
	argsOK   bool
}

func (l *loader) loadPrompt(file string) {
	data, ok := l.read(file, MaxPromptFileBytes)
	if !ok {
		return
	}
	text := string(data)
	if !checkText(&l.c, file, text) {
		return
	}
	fm, ok := splitFrontMatter(&l.c, file, text)
	if !ok {
		return
	}
	root, ok := parseFrontMatter(&l.c, file, fm, promptKeys())
	if !ok {
		return
	}
	r := promptReader{fieldReader: fieldReader{c: &l.c, file: file}, argLines: map[string]int{}, argsOK: true}
	prompt := r.decode(root, strings.TrimSuffix(path.Base(file), config.AgentPromptSuffix))
	if len(fm.body) > MaxPromptBodyBytes {
		l.c.errorf(file, fm.bodyLine, RuleBodySize, "the body must be at most %d bytes", MaxPromptBodyBytes)
		return
	}
	if r.argsOK {
		r.placeholders(fm.body, fm.bodyLine)
	}
	prompt.File = file
	prompt.Body = fm.body
	prompt.SHA256 = digest(data)
	l.pack.Prompts = append(l.pack.Prompts, prompt)
}

func (r *promptReader) decode(root *yaml.Node, stem string) Prompt {
	var prompt Prompt
	lines := map[string]int{}
	for i := 0; i+1 < len(root.Content); i += pairSize {
		key, value := root.Content[i], root.Content[i+1]
		line := fileLine(key.Line)
		lines[key.Value] = line
		switch key.Value {
		case "name":
			prompt.Name = r.text(value, line, RuleName, "name")
		case "title":
			prompt.Title = r.text(value, line, RuleTitle, "title")
		case "description":
			prompt.Description = r.text(value, line, RuleDescription, "description")
		case "arguments":
			prompt.Arguments = r.arguments(value, line)
		}
	}
	r.checkName(prompt.Name, lines["name"], stem)
	r.checkTitle(prompt.Title, lines["title"])
	r.checkDescription(prompt.Description, lines["description"])
	return prompt
}

// text returns a string value, or reports that the key needs one. The decoded
// value is checked by the rules of every file: escapes of a quoted scalar can
// write characters the file does not hold.
func (r *fieldReader) text(value *yaml.Node, line int, rule Rule, key string) string {
	s, ok := stringValue(value)
	if !ok {
		r.c.errorf(r.file, line, rule, "%s must be a string", key)
		return s
	}
	checkValue(r.c, r.file, line, s)
	return s
}

// lineOr returns line, or the opening fence's line for a key that is absent.
func lineOr(line int) int { return max(line, 1) }

func (r *promptReader) checkName(name string, line int, stem string) {
	switch {
	case line == 0:
		r.c.errorf(r.file, 1, RuleName, "the front matter needs a name")
	case !ident.ValidContentName(name):
		r.c.errorf(r.file, line, RuleName, "name must match %s", ident.ContentNamePattern)
	case strings.HasPrefix(name, ReservedPromptPrefix):
		r.c.errorf(r.file, line, RuleName, "a prompt name may not start with %s", ReservedPromptPrefix)
	case name != stem:
		r.c.errorf(r.file, line, RuleName, "name must equal the file name without %s", config.AgentPromptSuffix)
	}
}

func (r *fieldReader) checkTitle(title string, line int) {
	switch {
	case line == 0 || title == "":
		r.c.errorf(r.file, lineOr(line), RuleTitle, "the front matter needs a title")
	case strings.ContainsAny(title, "\n\t"):
		r.c.errorf(r.file, line, RuleTitle, "title must be one line")
	case utf8.RuneCountInString(title) > MaxTitleChars:
		r.c.errorf(r.file, line, RuleTitle, "title must be at most %d characters", MaxTitleChars)
	}
}

func (r *fieldReader) checkDescription(description string, line int) {
	switch {
	case line == 0 || description == "":
		r.c.errorf(r.file, lineOr(line), RuleDescription, "the front matter needs a description")
	case utf8.RuneCountInString(description) > MaxDescriptionChars:
		r.c.errorf(r.file, line, RuleDescription, "description must be at most %d characters", MaxDescriptionChars)
	case !strings.HasPrefix(description, DescriptionLead):
		r.c.errorf(r.file, line, RuleDescription, "description must start with %q", DescriptionLead)
	}
}

// arguments checks the length of the list before it reads an entry.
func (r *promptReader) arguments(value *yaml.Node, line int) []Argument {
	if value.Kind != yaml.SequenceNode {
		r.argsOK = false
		r.c.errorf(r.file, line, RuleArguments, "arguments must be a list")
		return nil
	}
	if len(value.Content) > MaxPromptArguments {
		r.argsOK = false
		r.c.errorf(r.file, line, RuleArguments, "a prompt has at most %d arguments", MaxPromptArguments)
		return nil
	}
	args := make([]Argument, 0, len(value.Content))
	for _, item := range value.Content {
		if item.Kind != yaml.MappingNode {
			r.argsOK = false
			r.c.errorf(r.file, fileLine(item.Line), RuleArgument, "an argument must be a mapping")
			continue
		}
		args = append(args, r.argument(item))
	}
	return args
}

func (r *promptReader) argument(item *yaml.Node) Argument {
	var arg Argument
	lines := map[string]int{}
	for i := 0; i+1 < len(item.Content); i += pairSize {
		key, value := item.Content[i], item.Content[i+1]
		line := fileLine(key.Line)
		lines[key.Value] = line
		switch key.Value {
		case "name":
			arg.Name = r.text(value, line, RuleArgument, "an argument name")
		case "description":
			arg.Description = r.text(value, line, RuleArgument, "an argument description")
			if utf8.RuneCountInString(arg.Description) > MaxDescriptionChars {
				r.c.errorf(r.file, line, RuleArgument, "an argument description must be at most %d characters",
					MaxDescriptionChars)
			}
		case "kind":
			arg.Kind = ArgumentKind(r.text(value, line, RuleArgument, "an argument kind"))
		case "types":
			arg.Types = r.types(value, line, RuleArgument, "types", MaxArgumentTypes)
		case "required":
			required, ok := boolValue(value)
			if !ok {
				r.c.errorf(r.file, line, RuleArgument, "required must be true or false")
			}
			arg.Required = required
		}
	}
	itemLine := fileLine(item.Line)
	nameLine := lineOr(lines["name"])
	switch _, dup := r.argLines[arg.Name]; {
	case !ident.ValidContentName(arg.Name):
		r.argsOK = false
		r.c.errorf(r.file, lineOr(max(lines["name"], itemLine)), RuleArgument,
			"an argument name must match %s", ident.ContentNamePattern)
	case dup:
		r.c.errorf(r.file, nameLine, RuleArgument, "two arguments are named the same")
	default:
		r.argLines[arg.Name] = nameLine
	}
	switch arg.Kind {
	case ArgumentConnection, ArgumentResource, ArgumentText:
	default:
		r.c.errorf(r.file, max(lines["kind"], itemLine), RuleArgument, "an argument kind is %s, %s or %s",
			ArgumentConnection, ArgumentResource, ArgumentText)
	}
	if lines["types"] != 0 && arg.Kind != ArgumentResource {
		r.c.errorf(r.file, lines["types"], RuleArgument, "only a %s argument may name types", ArgumentResource)
	}
	return arg
}

// types reads a list of resource types, each a resource type key (see Use).
// It checks the length of the list before it reads an entry. A value that
// breaks a text rule is reported by that rule alone.
func (r *fieldReader) types(value *yaml.Node, line int, rule Rule, key string, limit int) []string {
	if value.Kind != yaml.SequenceNode {
		r.c.errorf(r.file, line, rule, "%s must be a list", key)
		return nil
	}
	if len(value.Content) > limit {
		r.c.errorf(r.file, line, rule, "%s holds at most %d types", key, limit)
		return nil
	}
	types := make([]string, 0, len(value.Content))
	for _, item := range value.Content {
		itemLine := fileLine(item.Line)
		typ, ok := stringValue(item)
		if ok && !checkValue(r.c, r.file, itemLine, typ) {
			continue
		}
		if !ok || len(typ) > MaxTypeBytes || !resourceTypeKey(typ) {
			r.c.errorf(r.file, itemLine, rule,
				"a type must be a resource type key, <provider>:<path>, of at most %d bytes", MaxTypeBytes)
			continue
		}
		types = append(types, typ)
	}
	return types
}

// placeholders allows {{name}} for an argument name and nothing else: no
// condition, loop, include, else branch, comment or spaced name. Every
// argument is used at least once. Nothing is filled in.
func (r *promptReader) placeholders(body string, bodyLine int) {
	used := make(map[string]bool, len(r.argLines))
	line, counted := bodyLine, 0
	for offset := 0; ; {
		at := strings.Index(body[offset:], placeholderOpen)
		if at < 0 {
			break
		}
		at += offset
		line += strings.Count(body[counted:at], "\n")
		counted = at
		inner := body[at+len(placeholderOpen):]
		end := strings.Index(inner, placeholderClose)
		if end < 0 {
			r.c.errorf(r.file, line, RulePlaceholder, "a %s has no %s", placeholderOpen, placeholderClose)
			break
		}
		name := inner[:end]
		if _, ok := r.argLines[name]; ok {
			used[name] = true
		} else {
			r.c.errorf(r.file, line, RulePlaceholder,
				"only {{argument}} placeholders are allowed, naming an argument of the prompt")
		}
		offset = at + len(placeholderOpen) + end + len(placeholderClose)
	}
	for name, argLine := range r.argLines {
		if !used[name] {
			r.c.errorf(r.file, argLine, RuleUnusedArgument, "the body never uses an argument")
		}
	}
}
