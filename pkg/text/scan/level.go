package scan

import "github.com/omniviewdev/plugin-sdk/pkg/severity"

const (
	// levelWindow is how many bytes of a text are read for a level word that no field names.
	levelWindow = 256
	// maxLevelWord is the length of the longest word that names a step: informational.
	maxLevelWord = 13
	minLevelWord = 3
)

// Level returns the step that a word names, in any case: one of the six steps, or a way that programs write one. It
// returns the zero value for every other text. A number names no step, because pino, Python and syslog use different
// numbers for the same one.
func Level(word []byte) severity.Severity {
	step, _ := levelOf(word)
	return step
}

// levelOf returns the step that a word names, and whether the word is so plain that it is read anywhere in a text.
func levelOf(word []byte) (severity.Severity, bool) {
	for len(word) > 0 && word[0] == ' ' {
		word = word[1:]
	}
	for len(word) > 0 && word[len(word)-1] == ' ' {
		word = word[:len(word)-1]
	}
	if len(word) < minLevelWord || len(word) > maxLevelWord {
		return "", false
	}
	var low [maxLevelWord]byte
	for i, c := range word {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		low[i] = c
	}
	switch string(low[:len(word)]) {
	case "info":
		return severity.Info, true
	case "error":
		return severity.Error, true
	case "warn", "warning":
		return severity.Warning, true
	case "debug":
		return severity.Debug, true
	case "fatal", "panic", "critical":
		return severity.Fatal, true
	case "trace":
		return severity.Trace, true
	case "trc", "trce", "finest", "finer":
		return severity.Trace, false
	case "dbg", "dbug", "fine":
		return severity.Debug, false
	case "inf", "information", "informational", "notice":
		return severity.Info, false
	case "wrn":
		return severity.Warning, false
	case "err", "eror", "severe", "fail":
		return severity.Error, false
	case "ftl", "crit", "dpanic", "alert", "emerg", "emergency":
		return severity.Fatal, false
	default:
		return "", false
	}
}

// findLevel returns the first level word that ends within the first bytes of b[i:end], up to b[limit]. A word that is a
// part of a longer name, a file or a path, as in error-free or app.error, is none. Short words such as ERR count in
// capitals, in brackets or before a colon.
func findLevel(b []byte, i, end, limit int) (severity.Severity, Range) {
	end = min(end, limit+1)
	for i < end {
		for i < end && !isWordByte(b[i]) {
			i++
		}
		start := i
		for i < end && isWordByte(b[i]) {
			i++
		}
		if i > limit {
			break
		}
		if i-start < minLevelWord || i-start > maxLevelWord || insideName(b, start, i) {
			continue
		}
		if step, plain := levelOf(b[start:i]); step != "" && (plain || standsOut(b, start, i)) {
			return step, span(start, i)
		}
	}
	return "", Range{}
}

func insideName(b []byte, start, end int) bool {
	return start > 0 && joins(b[start-1], start > 1 && isWordByte(b[start-2])) ||
		end < len(b) && joins(b[end], end+1 < len(b) && isWordByte(b[end+1]))
}

// joins reports whether c makes one name of the words on both sides of it. more says that there is one on the far side.
func joins(c byte, more bool) bool {
	return c == '/' || c == '\\' || more && (c == '.' || c == '-')
}

func standsOut(b []byte, start, end int) bool {
	if b[start] < 'a' && b[end-1] < 'a' {
		return true
	}
	if end == len(b) {
		return false
	}
	if b[end] == ':' || start == 0 {
		return b[end] == ':'
	}
	before, after := b[start-1], b[end]
	return before == '[' && after == ']' || before == '<' && after == '>' || before == '(' && after == ')'
}

// levelOfMessage looks for a level word in the message of a line that says none outside it.
func (s *Scanner) levelOfMessage() {
	if s.r.Level == "" && s.word == "" && s.told != roleNone {
		b := s.r.Bytes(s.text, s.r.Message)
		s.r.Level, _ = findLevel(b, 0, len(b), levelWindow)
	}
}
