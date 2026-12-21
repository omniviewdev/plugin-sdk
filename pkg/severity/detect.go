package severity

const (
	// bareWindow is how many bytes from the start of the line Detect reads for a level word that has no key.
	bareWindow = 256
	// maxWord is the length of the longest word that names a step: critical.
	maxWord = 8
	// klogHeaderLen is the length of klog's header up to the end of the time: the letter, mmdd, a space, hh:mm:ss.
	klogHeaderLen = 14
	// esc starts an ANSI escape.
	esc = 0x1b
	// backslash starts an escape in a quoted string.
	backslash = '\\'
)

// Detect returns the step that a log line says about itself, or the zero value, unknown, when it says none or when
// it is not sure. It reads, in this order:
//
//  1. klog's header at the start of the line: I, W, E or F, a date that exists (mmdd), a space and a time (hh:mm:ss).
//  2. A level key, anywhere in the line: "level", "lvl" or "severity" (and "@level"), in JSON ("level":"error") or in
//     logfmt (level=error), in any case. The whole value must name a step: error-free is not error. The first key
//     whose value names a step is the answer. Text inside a quoted value is never a key, so a message that says
//     level=error does not set the level. A value that names no step is skipped, and so is not read as a word.
//  3. A level word in the first 256 bytes: trace, debug, info, warn, warning, error, fatal, panic or critical, in any
//     case, as a whole word. The first one is the answer. A word that is itself a key (error=timeout, "error":null)
//     is not read.
//
// A key's value also names a step by notice (info), err (error) and crit (fatal). Nothing else is guessed: a word
// inside a longer word (errors, terror, error_code) is no match. A number is no step: pino and bunyan write 30 for
// info, Python writes 30 for warning, and syslog writes 3 for error, so a number says nothing without the writer's
// scale. A syslog priority (<3>) is not read for the same reason; a word after it is.
//
// Detect steps over ANSI escapes, so that a coloured line is read as the plain one, also in a keyed value. It only
// reads the line, allocates nothing and makes one pass over the line plus one over each quoted string. It is the
// one detector that the SDK's readers share; the code that owns a source that states its level (a lifecycle line)
// uses that level and does not call it.
func Detect(line []byte) Severity {
	i := 0
	for i < len(line) && line[i] == esc {
		i = skipEscape(line, i)
	}
	if s := klog(line[i:]); s != "" {
		return s
	}
	s := scan{line: line}
	if found := s.walk(i, len(line), true); found != "" {
		return found
	}
	return s.first
}

// scan holds the line and the first level word that Detect has read in it.
type scan struct {
	line  []byte
	first Severity
}

// walk reads line[i:to]. At the top level it reads keys and quoted strings. Inside a quoted string it reads words
// only. It returns the step of a key that names one, or "".
func (s *scan) walk(i, to int, top bool) Severity {
	for i < to {
		c := s.line[i]
		switch {
		case c == esc:
			i = skipEscape(s.line, i)
		case c == backslash && !top:
			i += 2
		case c == '"' && top:
			var found Severity
			if found, i = s.quoted(i); found != "" {
				return found
			}
		case isWordByte(c):
			var found Severity
			if found, i = s.word(i, top); found != "" {
				return found
			}
		default:
			i++
		}
	}
	return ""
}

// word reads the word that starts at line[i]. It returns the step of the key that it is, and the index after what
// was read.
func (s *scan) word(i int, top bool) (Severity, int) {
	end := wordEnd(s.line, i)
	w, ok := lower(s.line[i:end])
	if !ok {
		return "", end
	}
	if top && isKeyName(w) {
		if next, isKey := afterKey(s.line, end); isKey {
			return s.value(next)
		}
	}
	if s.first == "" && end <= bareWindow {
		if _, isKey := afterKey(s.line, end); !isKey {
			s.first = bareStep(w)
		}
	}
	return "", end
}

// quoted reads the string that starts with a quote at line[i]. A string that holds a level key's name and is
// followed by a delimiter is a key. Any other string is read for words.
func (s *scan) quoted(i int) (Severity, int) {
	end := stringEnd(s.line, i+1, '"')
	if end < len(s.line) && isKeyString(s.line[i+1:end]) {
		if next, isKey := afterKey(s.line, end); isKey {
			return s.value(next)
		}
	}
	s.walk(i+1, end, false)
	return "", min(end+1, len(s.line))
}

// value reads the value of a key, which starts at line[i]. It returns the step that the value names when its whole
// text is one, and otherwise the index after the value, so that its text is not read again as words.
func (s *scan) value(i int) (Severity, int) {
	line := s.line
	i = skipEscapes(line, skipSpaces(line, i))
	var quote byte
	if i < len(line) && (line[i] == '"' || line[i] == '\'') {
		quote = line[i]
		i++
	}
	start := i
	i = skipEscapes(line, i)
	end := wordEnd(line, i)
	if w, ok := lower(line[i:end]); ok {
		if step := valueStep(w); step != "" && valueEnds(line, skipEscapes(line, end), quote) {
			return step, end
		}
	}
	if quote != 0 {
		return "", min(stringEnd(line, start, quote)+1, len(line))
	}
	for start < len(line) && !isValueEnd(line[start]) {
		start++
	}
	return "", start
}

// klog returns the step of a line that starts with klog's header, such as I1221 10:00:00.123456, or "".
func klog(b []byte) Severity {
	if len(b) < klogHeaderLen || b[5] != ' ' || !klogDate(b[1:5]) || !klogTime(b[6:klogHeaderLen]) {
		return ""
	}
	switch b[0] {
	case 'I':
		return Info
	case 'W':
		return Warning
	case 'E':
		return Error
	case 'F':
		return Fatal
	default:
		return ""
	}
}

// klogDate reports whether b is mmdd of a date that exists in some year.
func klogDate(b []byte) bool {
	month, day := twoDigits(b[0], b[1]), twoDigits(b[2], b[3])
	return month >= 1 && month <= 12 && day >= 1 && day <= 31
}

// klogTime reports whether b is hh:mm:ss.
func klogTime(b []byte) bool {
	return twoDigits(b[0], b[1]) >= 0 && b[2] == ':' && twoDigits(b[3], b[4]) >= 0 && b[5] == ':' &&
		twoDigits(b[6], b[7]) >= 0
}

// twoDigits returns the number that the two bytes write, or -1 when they are not digits.
func twoDigits(a, b byte) int {
	if a < '0' || a > '9' || b < '0' || b > '9' {
		return -1
	}
	return int(a-'0')*10 + int(b-'0')
}

// skipEscape returns the index after the ANSI escape that starts at line[i]. An escape that is not a control
// sequence is the escape byte alone. A control sequence that the line ends in the middle of runs to the end.
func skipEscape(line []byte, i int) int {
	i++
	if i >= len(line) || line[i] != '[' {
		return i
	}
	i++
	for i < len(line) && line[i] >= 0x20 && line[i] <= 0x3f { // parameter and intermediate bytes
		i++
	}
	if i < len(line) && line[i] >= 0x40 && line[i] <= 0x7e { // the final byte
		i++
	}
	return i
}

// skipEscapes returns the index after the run of ANSI escapes that starts at line[i].
func skipEscapes(line []byte, i int) int {
	for i < len(line) && line[i] == esc {
		i = skipEscape(line, i)
	}
	return i
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// wordEnd returns the index after the run of word bytes that starts at line[i].
func wordEnd(line []byte, i int) int {
	for i < len(line) && isWordByte(line[i]) {
		i++
	}
	return i
}

// stringEnd returns the index of the quote that ends the string whose text starts at line[i], or len(line) when the
// line ends first. A backslash escapes the byte after it.
func stringEnd(line []byte, i int, quote byte) int {
	for i < len(line) {
		switch line[i] {
		case quote:
			return i
		case backslash:
			i += 2
		default:
			i++
		}
	}
	return len(line)
}

// word is a word in lower case that is at most maxWord bytes long. Its zero tail is not part of it.
type word struct {
	b [maxWord]byte
	n int
}

// lower returns w in lower case, and false when it is longer than any word that names a step.
func lower(w []byte) (word, bool) {
	var out word
	if len(w) > maxWord {
		return out, false
	}
	for i, c := range w {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out.b[i] = c
	}
	out.n = len(w)
	return out, true
}

func isKeyName(w word) bool {
	switch string(w.b[:w.n]) {
	case "level", "lvl", "severity":
		return true
	default:
		return false
	}
}

// isKeyString reports whether the text of a quoted string is the name of a level key, with or without a leading @.
func isKeyString(text []byte) bool {
	if len(text) > 0 && text[0] == '@' {
		text = text[1:]
	}
	w, ok := lower(text)
	return ok && isKeyName(w)
}

// bareStep is the step of a level word that has no key.
func bareStep(w word) Severity {
	switch string(w.b[:w.n]) {
	case "trace":
		return Trace
	case "debug":
		return Debug
	case "info":
		return Info
	case "warn", "warning":
		return Warning
	case "error":
		return Error
	case "fatal", "panic", "critical":
		return Fatal
	default:
		return ""
	}
}

// valueStep is the step that a key's value names: the bare words, and notice, err and crit.
func valueStep(w word) Severity {
	switch string(w.b[:w.n]) {
	case "notice":
		return Info
	case "err":
		return Error
	case "crit":
		return Fatal
	default:
		return bareStep(w)
	}
}

// afterKey reports whether a key's name that ends at line[end] is followed by the delimiter of a key: an equals
// sign, or a colon after the name's closing quote, with spaces allowed on either side. It returns the index after
// the delimiter.
func afterKey(line []byte, end int) (int, bool) {
	i := end
	quoted := i < len(line) && (line[i] == '"' || line[i] == '\'')
	if quoted {
		i++
	}
	i = skipSpaces(line, i)
	if i < len(line) && (line[i] == '=' || quoted && line[i] == ':') {
		return i + 1, true
	}
	return 0, false
}

func skipSpaces(line []byte, i int) int {
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i
}

// isValueEnd reports whether c ends a value that has no quotes.
func isValueEnd(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', ',', '}', ']':
		return true
	default:
		return false
	}
}

// valueEnds reports whether a value ends at line[i]: at the end of the line, at its closing quote, or, for a value
// with no quotes, at a byte that ends one.
func valueEnds(line []byte, i int, quote byte) bool {
	switch {
	case i >= len(line):
		return true
	case quote != 0:
		return line[i] == quote
	default:
		return isValueEnd(line[i])
	}
}
