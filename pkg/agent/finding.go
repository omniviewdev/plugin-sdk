package agent

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Severity says whether a finding fails the pack.
type Severity string

// The severities.
const (
	// SeverityError fails the pack.
	SeverityError Severity = "error"
	// SeverityWarning is reported and does not fail the pack.
	SeverityWarning Severity = "warning"
)

// Rule names the rule a finding breaks. The names are stable.
type Rule string

// The rules.
const (
	RulePluginID         Rule = "plugin-id"
	RuleManifestPath     Rule = "manifest-path"
	RuleMissing          Rule = "missing"
	RuleFileType         Rule = "file-type"
	RuleSymlink          Rule = "symlink"
	RuleHardLink         Rule = "hard-link"
	RuleChanged          Rule = "changed"
	RuleUndeclared       Rule = "undeclared"
	RuleTooManyEntries   Rule = "too-many-entries"
	RuleTooManyFindings  Rule = "too-many-findings"
	RuleRead             Rule = "read"
	RuleFileSize         Rule = "file-size"
	RuleFolderSize       Rule = "folder-size"
	RuleUTF8             Rule = "utf8"
	RuleBOM              Rule = "bom"
	RuleShebang          Rule = "shebang"
	RuleControlCharacter Rule = "control-character"
	RuleFormatCharacter  Rule = "format-character"
	RuleEnvelopeTag      Rule = "envelope-tag"
	RuleHostText         Rule = "host-text"
	RuleFrontMatter      Rule = "front-matter"
	RuleUnknownKey       Rule = "unknown-key"
	RuleHeading          Rule = "heading"
	RuleName             Rule = "name"
	RuleTitle            Rule = "title"
	RuleDescription      Rule = "description"
	RuleArguments        Rule = "arguments"
	RuleArgument         Rule = "argument"
	RulePlaceholder      Rule = "placeholder"
	RuleUnusedArgument   Rule = "unused-argument"
	RuleBodySize         Rule = "body-size"
	RuleSkillFolder      Rule = "skill-folder"
	RuleAppliesTo        Rule = "applies-to"
	RuleSignals          Rule = "signals"
	RuleUses             Rule = "uses"
	RuleCitation         Rule = "citation"
	RuleUnusedUse        Rule = "unused-use"
	RuleSteps            Rule = "steps"
	RuleReference        Rule = "reference"
	RuleEvals            Rule = "evals"
)

// Finding is one broken rule. Its message is a fixed sentence of this package
// and never holds text of the pack. A path the manifest does not declare is
// shown with every byte outside printable ASCII escaped.
type Finding struct {
	// File is the bundle path, such as agent/prompts/explain.prompt.md.
	File string `json:"file"`
	// Line is 1-based, or 0 for a rule about the whole file.
	Line int `json:"line"`
	// Rule names the rule.
	Rule Rule `json:"rule"`
	// Severity is error or warning.
	Severity Severity `json:"severity"`
	// Message says what is wrong in one sentence.
	Message string `json:"message"`
}

// ValueFreeProblem gives the line and the sentence, which hold no text of the pack, to a report that quotes only such
// problems (see contract.DataFileInvalid). The file is the caller's to name.
func (f Finding) ValueFreeProblem() (string, int, string) {
	return "", f.Line, f.Message
}

// HasErrors reports whether any finding is an error.
func HasErrors(findings []Finding) bool {
	for _, f := range findings {
		if f.Severity == SeverityError {
			return true
		}
	}
	return false
}

type findingKey struct {
	file string
	line int
	rule Rule
}

// findings collects at most one finding per file, line and rule, and at most
// MaxFindings-1 of them; sorted adds the finding that says the list was cut.
// When the list is full, an error takes the place of a warning, so a warning
// never hides an error. The finding that says the list was cut is an error
// when an error was cut, so that warnings alone never fail a pack.
type findings struct {
	list     []Finding
	seen     map[findingKey]struct{}
	cut      bool
	cutError bool
}

func (c *findings) errorf(file string, line int, rule Rule, format string, args ...any) {
	c.addf(SeverityError, file, line, rule, format, args...)
}

func (c *findings) warnf(file string, line int, rule Rule, format string, args ...any) {
	c.addf(SeverityWarning, file, line, rule, format, args...)
}

func (c *findings) addf(severity Severity, file string, line int, rule Rule, format string, args ...any) {
	key := findingKey{file: file, line: line, rule: rule}
	if _, dup := c.seen[key]; dup {
		return
	}
	if len(c.list) == MaxFindings-1 {
		c.cut = true
		if severity == SeverityWarning || !c.dropWarning() {
			c.cutError = c.cutError || severity == SeverityError
			return
		}
	}
	if c.seen == nil {
		c.seen = map[findingKey]struct{}{}
	}
	c.seen[key] = struct{}{}
	c.list = append(c.list, Finding{
		File: shownPath(file), Line: line, Rule: rule, Severity: severity, Message: fmt.Sprintf(format, args...),
	})
}

// dropWarning removes the last warning of the list, and reports whether there
// was one.
func (c *findings) dropWarning() bool {
	for i := len(c.list) - 1; i >= 0; i-- {
		if c.list[i].Severity == SeverityWarning {
			c.list = slices.Delete(c.list, i, i+1)
			return true
		}
	}
	return false
}

// sorted returns the findings by file, line and rule, then the finding that
// says the list was cut, if it was.
func (c *findings) sorted() []Finding {
	slices.SortFunc(c.list, func(a, b Finding) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line),
			strings.Compare(string(a.Rule), string(b.Rule)))
	})
	if c.cut {
		severity := SeverityWarning
		if c.cutError {
			severity = SeverityError
		}
		c.list = append(c.list, Finding{
			File: agentDir, Rule: RuleTooManyFindings, Severity: severity,
			Message: fmt.Sprintf("more than %d findings; the rest are not shown", MaxFindings-1),
		})
	}
	return c.list
}

// maxShownPathBytes bounds a path shown in a finding.
const maxShownPathBytes = 256

// shownPath escapes every byte of a path outside printable ASCII, the
// backslash and the angle brackets, so that a file name cannot forge another
// finding, a tag or hidden text.
func shownPath(p string) string {
	const hex = "0123456789abcdef"
	var out strings.Builder
	for i := range len(p) {
		b := p[i]
		escape := b < ' ' || b > '~' || b == '\\' || b == '<' || b == '>'
		if out.Len() >= maxShownPathBytes {
			out.WriteString("...")
			break
		}
		if escape {
			out.WriteString(`\x`)
			out.WriteByte(hex[b>>4])
			out.WriteByte(hex[b&0xf])
		} else {
			out.WriteByte(b)
		}
	}
	return out.String()
}
