package view

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// Issue is one problem of a view file. Its message and hint are fixed sentences and its path is made of the names of
// the format and of positions, so it holds nothing that the file chose, but one thing: the message of a wrong role says
// the role where it is a bare word of at most 16 letters, - or _.
type Issue struct {
	// File is the name of the file, as the caller of Check gave it. It is empty for Decode, for Resolve and for a
	// problem of all the files together.
	File string `json:"file,omitempty"`
	// Line is the line of the file, or 0.
	Line int `json:"line,omitempty"`
	// Path is the place in the file as an RFC 6901 pointer, such as /sections/1/rows/1/label. It is empty for a problem
	// of the whole file.
	Path string `json:"path,omitempty"`
	// Message says what is wrong.
	Message string `json:"message"`
	// Hint says what to write in its place.
	Hint string `json:"hint,omitempty"`
	// More is set on the one issue that counts those that were left out.
	More int `json:"more,omitempty"`
	// LeftOut is set where the issue costs its section alone: the file has a word or a member that this version does
	// not know, and the view that is returned is without that section. An app draws the rest and notes the issue. To
	// the one who writes the file it is an issue like any other.
	LeftOut bool `json:"left_out,omitempty"`
	// unknown is set on a word or a member that this version does not have.
	unknown bool
}

// ValueFreeProblem gives the line and the sentence to a report that quotes only problems which hold nothing that a
// file chose, but what Issue says it may (see contract.DataFileInvalid). The place is given by Place.
func (i Issue) ValueFreeProblem() (string, int, string) { return "", i.Line, i.Message }

// Place gives the pointer to the place in the file and what to write there.
func (i Issue) Place() (string, string) { return i.Path, i.Hint }

// String writes the issue as file:line: path: message. Fix: hint.
func (i Issue) String() string {
	var out strings.Builder
	if i.File != "" {
		out.WriteString(i.File)
		if i.Line > 0 {
			out.WriteByte(':')
			out.WriteString(strconv.Itoa(i.Line))
		}
		out.WriteString(": ")
	} else if i.Line > 0 {
		out.WriteString("line " + strconv.Itoa(i.Line) + ": ")
	}
	if i.Path != "" {
		out.WriteString(i.Path)
		out.WriteString(": ")
	}
	out.WriteString(i.Message)
	if i.Hint != "" {
		out.WriteString(" Fix: ")
		out.WriteString(i.Hint)
	}
	return out.String()
}

// issues keeps the first MaxIssues issues and counts the others, so that a file that is wrong everywhere costs no more
// memory than its size.
type issues struct {
	kept []Issue
	more int
	// leftOut counts the issues that cost a section alone, kept or not.
	leftOut int
}

func (s *issues) full() bool { return len(s.kept) >= MaxIssues }

// count is the number of issues that were added, kept or not.
func (s *issues) count() int { return len(s.kept) + s.more }

func (s *issues) add(issue Issue) {
	if issue.LeftOut {
		s.leftOut++
	}
	if s.full() {
		s.more++
		return
	}
	s.kept = append(s.kept, issue)
}

// sortFrom puts the issues that were added after the first from in the order of the lines of their file.
func (s *issues) sortFrom(from int) {
	slices.SortStableFunc(s.kept[from:], func(a, b Issue) int { return cmp.Compare(a.Line, b.Line) })
}

func (s *issues) list() []Issue {
	if s.more > 0 {
		return append(s.kept, Issue{
			Message: "and " + strconv.Itoa(s.more) + " more", More: s.more,
			// So that a reader of the list alone tells a view that is drawn as Result.Drawn does.
			LeftOut: s.leftOut == s.count(),
		})
	}
	return s.kept
}
