package eval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Names of the result files of one skill's run.
const (
	BaselineFile  = "baseline.json"
	WithSkillFile = "with-skill.json"
	GradingFile   = "grading.json"
)

const (
	// deleteChar is the DEL character.
	deleteChar = 0x7f
	// firstSupplementary is the first code point that UTF-16 writes as a surrogate pair.
	firstSupplementary = 0x10000
)

// Hidden reports the characters that hide or move other text: the DEL and
// control characters, every format character (directional controls and
// zero-width characters among them), every variation selector and every other
// default-ignorable code point, and the line and paragraph separators.
func Hidden(r rune) bool {
	if r < utf8.RuneSelf {
		return r == deleteChar || (r < ' ' && r != '\n' && r != '\t')
	}
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
		unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// Encode returns v as indented JSON for a result file. Every character that
// can hide or move text (see Hidden) is written as an escape, so a runner's
// text cannot reach a terminal or an editor as one.
func Encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	data := buf.Bytes()
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		switch {
		case r == deleteChar, r >= utf8.RuneSelf && Hidden(r):
			out = appendEscape(out, r)
		default:
			out = append(out, data[i:i+size]...)
		}
		i += size
	}
	return out, nil
}

func appendEscape(out []byte, r rune) []byte {
	if r >= firstSupplementary {
		high, low := utf16.EncodeRune(r)
		return fmt.Appendf(out, `\u%04x\u%04x`, high, low)
	}
	return fmt.Appendf(out, `\u%04x`, r)
}

// OutputFile is one result file.
type OutputFile struct {
	Name string
	Data []byte
}

type answerFile struct {
	Skill       string       `json:"skill"`
	SkillSHA256 string       `json:"skill_sha256"`
	Cases       []answerCase `json:"cases"`
}

type answerCase struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
	Answer string `json:"answer"`
}

type gradingFile struct {
	Skill       string        `json:"skill"`
	SkillSHA256 string        `json:"skill_sha256"`
	Summary     gradingCounts `json:"summary"`
	Cases       []gradedCase  `json:"cases"`
}

type gradingCounts struct {
	Assertions int `json:"assertions"`
	Baseline   int `json:"baseline_met"`
	WithSkill  int `json:"with_skill_met"`
}

type gradedCase struct {
	ID         int               `json:"id"`
	Name       string            `json:"name"`
	Assertions []gradedAssertion `json:"assertions"`
}

type gradedAssertion struct {
	Text      string `json:"text"`
	Baseline  Grade  `json:"baseline"`
	WithSkill Grade  `json:"with_skill"`
}

// Files returns the three result files of the run, in the order baseline,
// with-skill, grading. They hold no time, path or environment value: only the
// pack's text, the digest of the skill, and what the runner and the grader said.
func (r *Result) Files() ([]OutputFile, error) {
	baseline := answerFile{Skill: r.Skill, SkillSHA256: r.SkillSHA256, Cases: make([]answerCase, 0, len(r.Cases))}
	withSkill := baseline
	withSkill.Cases = make([]answerCase, 0, len(r.Cases))
	counts := r.Counts()
	grading := gradingFile{
		Skill: r.Skill, SkillSHA256: r.SkillSHA256, Cases: make([]gradedCase, 0, len(r.Cases)),
		Summary: gradingCounts(counts),
	}
	for _, c := range r.Cases {
		baseline.Cases = append(baseline.Cases, answerCase{ID: c.ID, Name: c.Name, Prompt: c.Prompt, Answer: c.Baseline})
		withSkill.Cases = append(withSkill.Cases, answerCase{ID: c.ID, Name: c.Name, Prompt: c.Prompt, Answer: c.WithSkill})
		graded := gradedCase{ID: c.ID, Name: c.Name, Assertions: make([]gradedAssertion, 0, len(c.Assertions))}
		for i, text := range c.Assertions {
			graded.Assertions = append(graded.Assertions,
				gradedAssertion{Text: text, Baseline: c.BaselineGrades[i], WithSkill: c.WithSkillGrades[i]})
		}
		grading.Cases = append(grading.Cases, graded)
	}
	var files []OutputFile
	for _, f := range []struct {
		name string
		v    any
	}{{BaselineFile, baseline}, {WithSkillFile, withSkill}, {GradingFile, grading}} {
		data, err := Encode(f.v)
		if err != nil {
			return nil, err
		}
		files = append(files, OutputFile{Name: f.name, Data: data})
	}
	return files, nil
}
