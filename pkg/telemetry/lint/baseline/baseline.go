// Package baseline runs the telemetrylint analyzers over a set of packages and compares the
// findings with a committed baseline file, so CI can fail on new findings only.
//
// A finding is keyed by category, file (relative to a root directory, with forward slashes) and
// message. Line and column are not part of the key, and "line N" references inside messages are
// normalised, so edits elsewhere in a file do not resurface known findings. Keys are counted: a
// second copy of a known finding in the same file is new.
package baseline

import (
	"bufio"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// header is written at the top of every baseline file.
const header = `# telemetrylint baseline: accepted findings, one per line: category<TAB>file<TAB>message.
# Findings not listed here fail the check. Regenerate after fixing findings (never to accept new
# ones without review): telemetrylint -write-baseline <this file> ./...
`

const (
	fieldsPerEntry = 3       // category, file, message
	maxLineBytes   = 1 << 20 // generous limit for one baseline line
)

// lineRef matches "line 123" inside a message (for example "loop at line 42").
var lineRef = regexp.MustCompile(`\bline \d+\b`)

// Finding is one diagnostic with its position resolved.
type Finding struct {
	// Category is the diagnostic category (the message prefix), such as "raw-error".
	Category string
	// File is the file name, relative to the root when it lies under it, with forward slashes.
	File string
	// Line and Column locate the finding; they are not part of the baseline key.
	Line, Column int
	// Message is the diagnostic message without the "category: " prefix.
	Message string
}

// NewFinding builds a Finding from a diagnostic's file name, position, category and message.
// The file is made relative to root (when it lies under root) and the "category: " prefix is
// stripped from the message.
func NewFinding(root, filename string, line, column int, category, message string) Finding {
	file := filename
	if root != "" {
		if rel, err := filepath.Rel(root, filename); err == nil && !strings.HasPrefix(rel, "..") {
			file = rel
		}
	}
	return Finding{
		Category: category,
		File:     filepath.ToSlash(file),
		Line:     line,
		Column:   column,
		Message:  strings.TrimPrefix(message, category+": "),
	}
}

// Key is the line-insensitive identity of the finding in a baseline.
func (f Finding) Key() string {
	msg := lineRef.ReplaceAllString(f.Message, "line _")
	msg = strings.NewReplacer("\t", " ", "\n", " ").Replace(msg)
	return f.Category + "\t" + f.File + "\t" + msg
}

// String formats the finding as "file:line:col: category: message".
func (f Finding) String() string {
	return fmt.Sprintf("%s:%d:%d: %s: %s", f.File, f.Line, f.Column, f.Category, f.Message)
}

// Sort orders findings by file, line, column and message.
func Sort(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Category+a.Message < b.Category+b.Message
	})
}

// Baseline counts accepted findings by key.
type Baseline map[string]int

// Write writes the baseline for findings to w, sorted, one key per line.
func Write(w io.Writer, findings []Finding) error {
	keys := make([]string, 0, len(findings))
	for _, f := range findings {
		keys = append(keys, f.Key())
	}
	sort.Strings(keys)
	bw := bufio.NewWriter(w)
	if _, err := bw.WriteString(header); err != nil {
		return fmt.Errorf("write baseline: %w", err)
	}
	for _, k := range keys {
		if _, err := bw.WriteString(k + "\n"); err != nil {
			return fmt.Errorf("write baseline: %w", err)
		}
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("write baseline: %w", err)
	}
	return nil
}

// Read parses a baseline written by Write. Blank lines and lines starting with '#' are skipped.
func Read(r io.Reader) (Baseline, error) {
	b := Baseline{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), maxLineBytes)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(strings.SplitN(line, "\t", fieldsPerEntry)) != fieldsPerEntry {
			return nil, fmt.Errorf("baseline line %d: want category<TAB>file<TAB>message", n)
		}
		b[line]++
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read baseline: %w", err)
	}
	return b, nil
}

// Result is the outcome of comparing findings with a baseline.
type Result struct {
	// New are findings beyond the baselined count for their key, in input order.
	New []Finding
	// Fixed counts baseline entries no finding matched any more (the baseline can shrink).
	Fixed int
}

// Compare returns the findings not covered by b.
func Compare(b Baseline, findings []Finding) Result {
	left := make(map[string]int, len(b))
	for k, n := range b {
		left[k] = n
	}
	var res Result
	for _, f := range findings {
		k := f.Key()
		if left[k] > 0 {
			left[k]--
			continue
		}
		res.New = append(res.New, f)
	}
	for _, n := range left {
		res.Fixed += n
	}
	return res
}

// CountByCategory returns the number of findings per category.
func CountByCategory(findings []Finding) map[string]int {
	out := map[string]int{}
	for _, f := range findings {
		out[f.Category]++
	}
	return out
}
