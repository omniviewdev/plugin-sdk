package check

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// MaxIssues is the most issues that Validate returns besides the last one, which counts the rest. A pack that is wrong
// everywhere gives its author the first MaxIssues in a fixed order and the number that were left out, never a list as
// long as the pack.
const MaxIssues = 64

// Issue is one problem of a set of packs. It names the check and the field of the check that is wrong, in the words of
// the format, and says what is wrong.
//
// An issue never holds a name, a value or a word that a pack chose, since a pack is not trusted and an issue is shown
// to people and written to logs. Check is the id of the check when the id has the form that the format allows, and
// otherwise the position of the check, such as packs[1].checks[2]. A name that the pack chose inside a field, such as
// the name of a binding or of a param, shows as *, as it does in the refusals of DecodePack.
//
//nolint:errname // Issue is the name that the format gives the problem of a pack, as LoadError was the engine's.
type Issue struct {
	// Check is the id of the check, or its position when its id is not well formed. It is empty for a problem of the
	// whole set and for the line that counts the issues that were left out.
	Check string
	// Field is the field of the check, in the words of the pack: severity, params.*.schema, fixes[0].action, when. It is
	// the position of a pack for a problem of a pack, such as packs[0].schema. It is empty for the line that counts the
	// issues that were left out.
	Field string
	// Message says what is wrong in a fixed sentence.
	Message string
	// AuthorOnly is true for a rule that is newer than the member it is about: a limit or a form that a pack of the first
	// release could not break by the rules of that release. An author fixes it and a check that breaks only such rules
	// still loads, so a host that admits the packs of a plugin that is installed ignores these issues, and a tool that an
	// author runs shows them. A problem with any other rule is a refusal.
	AuthorOnly bool
}

// ValueFreeProblem gives the field and the sentence, which hold nothing that the pack chose, to a report that quotes
// only such problems (see contract.DataFileInvalid). The id of the check is left out.
func (i Issue) ValueFreeProblem() (string, int, string) {
	return i.Field, 0, i.Message
}

// Error implements error. It reads as the check, the field and the sentence.
func (i Issue) Error() string {
	switch {
	case i.Check != "":
		return i.Check + ": " + i.Field + ": " + i.Message
	case i.Field != "":
		return i.Field + ": " + i.Message
	default:
		return i.Message
	}
}

// issues collects the issues of one validation. It keeps the first MaxIssues and counts the others, so that the work of
// a validation is the size of the packs, and the memory it holds is not.
type issues struct {
	kept []Issue
	// left is the count of issues that were not kept, and leftRefusals the count of those that are refusals.
	left, leftRefusals int
	// refusals is the count of the issues that are refusals, kept or not.
	refusals int
}

func (s *issues) add(issue Issue) {
	if !issue.AuthorOnly {
		s.refusals++
	}
	s.keep(issue)
}

// keep holds an issue that has been counted as a refusal or not, or counts it as left out.
func (s *issues) keep(issue Issue) {
	if len(s.kept) < MaxIssues {
		s.kept = append(s.kept, issue)
		return
	}
	s.left++
	if !issue.AuthorOnly {
		s.leftRefusals++
	}
}

// merge adds the issues that a further rule found on the check whose issues begin at mark, and counts the left
// ones that it did not collect, of which leftRefusals are refusals. The issues of the check are then in the
// order of its fields, and those of one field keep the order in which they were found.
func (s *issues) merge(mark int, found []Issue, left, leftRefusals int) {
	s.refusals += leftRefusals
	for _, issue := range found {
		if !issue.AuthorOnly {
			s.refusals++
		}
	}
	all := append(slices.Clone(s.kept[mark:]), found...)
	slices.SortStableFunc(all, func(a, b Issue) int { return cmp.Compare(fieldRank(a.Field), fieldRank(b.Field)) })
	s.kept = s.kept[:mark]
	for _, issue := range all {
		s.keep(issue)
	}
	s.left += left
	s.leftRefusals += leftRefusals
}

// fieldRank is the position of a field among the fields of a check, in the order of Check. env is the
// environment in which the expressions compile, from bind on.
func fieldRank(field string) int {
	order := [...]string{
		"id", "version", "title", "description", "category", "class", "severity", "maturity", "target", "params",
		"needs", "bind", "env", "each.in", "each.as", "each.key", "each.part", "clock", "when", evidenceName,
		"message", "fixes", "explains", "same_as", "controls", "skill", "docs", "tests",
	}
	return slices.IndexFunc(order[:], func(name string) bool {
		rest, ok := strings.CutPrefix(field, name)
		return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
	})
}

// list returns the kept issues and, when there are more, a last one that counts them. It returns nil when there is no
// issue.
func (s *issues) list() []Issue {
	if s.left > 0 {
		s.kept = append(s.kept, Issue{
			Check: "", Field: "", Message: "and " + strconv.Itoa(s.left) + " more", AuthorOnly: s.leftRefusals == 0,
		})
	}
	return s.kept
}
