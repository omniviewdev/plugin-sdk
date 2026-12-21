package eval

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// Grade is the grade of one assertion.
type Grade struct {
	// Met says that the answer meets the assertion.
	Met bool `json:"met"`
	// Evidence is the grader's reason, at most MaxEvidenceBytes.
	Evidence string `json:"evidence,omitempty"`
}

// ParseGrades reads a grader's answer: one JSON object, {"results":[{"met":
// true,"evidence":"..."}]}, with exactly one result for each of n assertions.
// A key that is repeated or unknown, a value of another type, a second value
// and an evidence text that is too long or holds a control or format character
// are all refused. The error is always ErrGradeInvalid: it holds no byte of text.
func ParseGrades(text string, n int) ([]Grade, error) {
	if len(text) > MaxAnswerBytes || !utf8.ValidString(text) {
		return nil, ErrGradeInvalid
	}
	dec := json.NewDecoder(strings.NewReader(text))
	grades, ok := readGrades(dec, n)
	if !ok {
		return nil, ErrGradeInvalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, ErrGradeInvalid
	}
	return grades, nil
}

func readGrades(dec *json.Decoder, n int) ([]Grade, bool) {
	if !delim(dec, '{') {
		return nil, false
	}
	var grades []Grade
	seen := false
	for dec.More() {
		key, ok := stringToken(dec)
		if !ok || key != "results" || seen || !delim(dec, '[') {
			return nil, false
		}
		seen = true
		grades = make([]Grade, 0, n)
		for dec.More() {
			if len(grades) == n {
				return nil, false
			}
			grade, gradeOK := readGrade(dec)
			if !gradeOK {
				return nil, false
			}
			grades = append(grades, grade)
		}
		if !delim(dec, ']') {
			return nil, false
		}
	}
	if !delim(dec, '}') || !seen || len(grades) != n {
		return nil, false
	}
	return grades, true
}

func readGrade(dec *json.Decoder) (Grade, bool) {
	var grade Grade
	if !delim(dec, '{') {
		return grade, false
	}
	var hasMet, hasEvidence bool
	for dec.More() {
		key, ok := stringToken(dec)
		if !ok {
			return grade, false
		}
		switch {
		case key == "met" && !hasMet:
			token, err := dec.Token()
			met, isBool := token.(bool)
			if err != nil || !isBool {
				return grade, false
			}
			grade.Met, hasMet = met, true
		case key == "evidence" && !hasEvidence:
			evidence, textOK := stringToken(dec)
			if !textOK || len(evidence) > MaxEvidenceBytes || strings.IndexFunc(evidence, Hidden) >= 0 {
				return grade, false
			}
			grade.Evidence, hasEvidence = evidence, true
		default:
			return grade, false
		}
	}
	return grade, delim(dec, '}') && hasMet
}

func delim(dec *json.Decoder, want json.Delim) bool {
	token, err := dec.Token()
	got, ok := token.(json.Delim)
	return err == nil && ok && got == want
}

func stringToken(dec *json.Decoder) (string, bool) {
	token, err := dec.Token()
	text, ok := token.(string)
	return text, err == nil && ok
}
