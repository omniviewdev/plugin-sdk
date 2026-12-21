package severity

const (
	// bareWindow is how many bytes from the start of the line Detect reads for a level word that has no key.
	bareWindow = 256
	// maxWord is the length of the longest word that names a step: critical.
	maxWord = 8
	// klogPrefixLen is the length of klog's prefix up to the space: the letter, then the four digits of the date.
	klogPrefixLen = 5
	// esc starts an ANSI escape.
	esc = 0x1b
)

// Detect returns the step that a log line says about itself, or the zero value, unknown, when it says none or when
// it is not sure. It reads, in this order:
//
//  1. klog's prefix at the start of the line: I, W, E or F, then the four digits of the date, then a space.
//  2. A level key, anywhere in the line: "level", "lvl" or "severity" in JSON ("level":"error") or in logfmt
//     (level=error), in any case, with a value that names a step. The first key that does is the answer.
//  3. A level word in the first 256 bytes: trace, debug, info, warn, warning, error, fatal, panic or critical, in any
//     case, as a whole word. The first one is the answer. A word that is itself a key (error=timeout) is not read.
//
// A key's value also names a step by notice (info), err (error) and crit (fatal). Nothing else is guessed: a word
// inside a longer word (errors, terror, error_code) is not a match, and neither is a number (level=30).
//
// Detect steps over ANSI escapes, so that a coloured line is read as the plain one. It only reads the line and
// allocates nothing. It is the one detector that the SDK's readers share; the code that owns a source that states
// its level (a lifecycle line) uses that level and does not call it.
func Detect(line []byte) Severity {
	i := 0
	for i < len(line) && line[i] == esc {
		i = skipEscape(line, i)
	}
	if s := klog(line[i:]); s != "" {
		return s
	}

	var first Severity
	for i < len(line) {
		c := line[i]
		switch {
		case c == esc:
			i = skipEscape(line, i)
		case isWordByte(c):
			end := wordEnd(line, i)
			if word, ok := lower(line[i:end]); ok {
				if isKeyName(word) {
					if s := keyValue(line, end); s != "" {
						return s
					}
				} else if first == "" && end <= bareWindow && !isKey(line, end) {
					first = bareStep(word)
				}
			}
			i = end
		default:
			i++
		}
	}
	return first
}

// klog returns the step of a line that starts with klog's prefix, such as I1221 10:00:00.123456, or "".
func klog(b []byte) Severity {
	if len(b) <= klogPrefixLen || b[klogPrefixLen] != ' ' {
		return ""
	}
	for _, c := range b[1:klogPrefixLen] {
		if c < '0' || c > '9' {
			return ""
		}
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

func isKey(line []byte, end int) bool {
	_, ok := afterKey(line, end)
	return ok
}

func skipSpaces(line []byte, i int) int {
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i
}

// keyValue returns the step that the value of the level key that ends at line[end] names, or "".
func keyValue(line []byte, end int) Severity {
	i, ok := afterKey(line, end)
	if !ok {
		return ""
	}
	i = skipSpaces(line, i)
	if i < len(line) && (line[i] == '"' || line[i] == '\'') {
		i++
	}
	w, ok := lower(line[i:wordEnd(line, i)])
	if !ok {
		return ""
	}
	return valueStep(w)
}
