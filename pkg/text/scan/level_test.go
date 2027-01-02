package scan_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// unknown is the level of a line that states none.
const unknown severity.Severity = ""

type levelCase struct {
	name string
	line string
	want severity.Severity
}

// wordSteps are the words that are read anywhere in a text, with the step that each names.
func wordSteps() []struct {
	word string
	step severity.Severity
} {
	return []struct {
		word string
		step severity.Severity
	}{
		{"trace", severity.Trace},
		{"debug", severity.Debug},
		{"info", severity.Info},
		{"warn", severity.Warning},
		{"warning", severity.Warning},
		{"error", severity.Error},
		{"fatal", severity.Fatal},
		{"panic", severity.Fatal},
		{"critical", severity.Fatal},
	}
}

// padTo returns text padded on the left with filler that holds no word, so that text ends at byte end.
func padTo(end int, text string) string {
	return strings.Repeat("- ", (end-len(text))/2) + strings.Repeat("-", (end-len(text))%2) + text
}

// levelCases are the lines that severity.Detect is tested with too. Where the two differ on purpose, the name says so.
func levelCases() []levelCase {
	var cases []levelCase

	for _, tc := range []struct {
		prefix string
		want   severity.Severity
	}{
		{"I", severity.Info},
		{"W", severity.Warning},
		{"E", severity.Error},
		{"F", severity.Fatal},
	} {
		cases = append(cases,
			levelCase{"klog " + tc.prefix, tc.prefix + "1221 10:00:00.123456       1 main.go:10] a message", tc.want},
			levelCase{"klog " + tc.prefix + " with no message", tc.prefix + "0102 23:59:59.000001", tc.want},
		)
	}
	cases = append(cases,
		levelCase{"a field in an object without a name", `{"":{"level":"error"},"level":"info"}`, severity.Info},
		levelCase{"klog prefix wins over a word", "I1221 10:00:00.1 1 a.go:1] ERROR returned", severity.Info},
		levelCase{"klog prefix wins over a level key", "E1221 10:00:00.1 1 a.go:1] level=debug", severity.Error},
		levelCase{"klog after an escape", "\x1b[32mI1221 10:00:00.123456 1 a.go:1] ok", severity.Info},
		levelCase{"klog letter without the date is no prefix", "I am here", unknown},
		levelCase{"klog letter with three digits is no prefix", "E122 10:00:00 x", unknown},
		levelCase{"klog letter with a long number is no prefix", "E12210 10:00:00 x", unknown},
		levelCase{"klog letter then digits then a letter", "E1221x 10:00:00 x", unknown},
		levelCase{"klog lower case is no prefix", "e1221 10:00:00 x", unknown},
		levelCase{"klog letter that is not a level", "D1221 10:00:00 x", unknown},
		levelCase{"klog prefix that is not at the start", "x E1221 10:00:00 x", unknown},
	)

	for _, tc := range wordSteps() {
		title := strings.ToUpper(tc.word[:1]) + tc.word[1:]
		for _, form := range []string{strings.ToLower(tc.word), strings.ToUpper(tc.word), title} {
			cases = append(cases,
				levelCase{"word " + form, "2024-01-01T00:00:00Z " + form + " something happened", tc.step},
				levelCase{"bracketed " + form, "[" + form + "] something happened", tc.step},
				levelCase{"word at the start " + form, form + ": something happened", tc.step},
				levelCase{"word at the end " + form, "something happened " + form, tc.step},
			)
		}
		cases = append(cases,
			levelCase{"word inside a longer word " + tc.word, "prefix" + tc.word + " and " + tc.word + "suffix", unknown},
			levelCase{"word with a digit " + tc.word, tc.word + "1 and 2" + tc.word, unknown},
			levelCase{"word with an underscore " + tc.word, "the_" + tc.word + " and " + tc.word + "_code", unknown},
			levelCase{"word that is a key " + tc.word, tc.word + "=timeout " + tc.word + ` ="x"`, unknown},
		)
	}

	cases = append(cases,
		levelCase{"first word wins", "ERROR retrying after WARN", severity.Error},
		levelCase{"first word wins over a louder one", "INFO: the user reported a fatal error", severity.Info},
		levelCase{"a word that is not a level, then one", "request done debug", severity.Debug},
		levelCase{"errors=0", "errors=0 warnings=0", unknown},
		levelCase{"plural words", "3 errors and 2 warnings", unknown},
		levelCase{"on purpose: a short word counts in capitals", "NOTICE something", severity.Info},
		levelCase{"err is not a bare word", "err something", unknown},
		levelCase{"crit is not a bare word", "crit something", unknown},
		levelCase{"nothing to say", "GET /healthz 200 3ms", unknown},
		levelCase{"empty", "", unknown},
		levelCase{"one byte", "x", unknown},
	)

	// The first 256 bytes.
	cases = append(cases,
		levelCase{"word that ends at byte 256", padTo(256, "ERROR"), severity.Error},
		levelCase{"word that ends at byte 257", padTo(257, "ERROR"), unknown},
		levelCase{"word after byte 256", padTo(300, "ERROR"), unknown},
		levelCase{"json key after byte 256", padTo(300, `"level":"warn"`), severity.Warning},
		levelCase{"logfmt key after byte 256", padTo(300, "level=error"), severity.Error},
		levelCase{"a word before byte 256 and a key after it", "INFO " + padTo(300, `{"severity":"fatal"}`), severity.Fatal},
	)

	// A JSON level key and a logfmt level key, anywhere.
	for _, key := range []string{"level", "lvl", "severity", "LEVEL", "Severity"} {
		cases = append(cases,
			levelCase{"json " + key, `{"ts":1,"` + key + `":"error","msg":"x"}`, severity.Error},
			levelCase{"json spaced " + key, `{"` + key + `" : "debug"}`, severity.Debug},
			levelCase{"logfmt " + key, `ts=1 ` + key + `=warn msg=x`, severity.Warning},
			levelCase{"logfmt quoted " + key, `ts=1 ` + key + `="info" msg=x`, severity.Info},
			levelCase{"logfmt at the end " + key, `ts=1 msg=x ` + key + `=trace`, severity.Trace},
		)
	}
	for _, tc := range []struct {
		value string
		want  severity.Severity
	}{
		{"trace", severity.Trace},
		{"debug", severity.Debug},
		{"info", severity.Info},
		{"notice", severity.Info},
		{"warn", severity.Warning},
		{"warning", severity.Warning},
		{"err", severity.Error},
		{"error", severity.Error},
		{"fatal", severity.Fatal},
		{"panic", severity.Fatal},
		{"crit", severity.Fatal},
		{"critical", severity.Fatal},
		{"WARN", severity.Warning},
		{"Notice", severity.Info},
		{"CRIT", severity.Fatal},
	} {
		cases = append(cases,
			levelCase{"json value " + tc.value, `{"level":"` + tc.value + `"}`, tc.want},
			levelCase{"logfmt value " + tc.value, "level=" + tc.value + " msg=x", tc.want},
		)
	}
	cases = append(cases,
		levelCase{"the key wins over a word before it", `{"msg":"the error was handled","level":"info"}`, severity.Info},
		levelCase{"the key wins over a word in the message", "INFO config level=debug", severity.Debug},
		levelCase{"the first key wins", `{"level":"warn","severity":"error"}`, severity.Warning},
		levelCase{"a key with a value that is no level falls to the word", "ERROR level=5", severity.Error},
		levelCase{"a key with a number", `{"level":30,"msg":"x"}`, unknown},
		levelCase{"a key with a value that is not a level", "level=verbose msg=x", unknown},
		levelCase{"a key with a longer value", "level=errors msg=x", unknown},
		levelCase{"a key with an empty value", "level= msg=x", unknown},
		levelCase{"a key with no value", "level", unknown},
		levelCase{"a key that ends the line on a quote", `"level":"`, unknown},
		levelCase{"loglevel is a level key", "loglevel=error", severity.Error},
		levelCase{"on purpose: log_level is a level key", "log_level=notice", severity.Info},
		levelCase{"a key name in a value", "msg=level level2=5", unknown},
		levelCase{"a value after a space", "level = error", severity.Error},
		levelCase{"a number in the value", "level=error2", unknown},
	)

	// Text inside a value is not a key. The real key wins, whatever is quoted before it.
	cases = append(cases,
		levelCase{"a key inside a json value", `{"msg":"user supplied level=error","level":"info"}`, severity.Info},
		levelCase{"a quoted key inside a json value", `{"msg":"x \"level\":\"error\" y","level":"info"}`, severity.Info},
		levelCase{"a key inside a logfmt value", `msg="user supplied level=error" level=info`, severity.Info},
		levelCase{"a key inside a value, and no real key", `{"msg":"user supplied level=5"}`, unknown},
		levelCase{"a key inside a value, the word is read", `{"msg":"user supplied level=error"}`, severity.Error},
		levelCase{"an escaped backslash ends no value", `{"msg":"a\\","level":"warn"}`, severity.Warning},
		levelCase{"an escaped quote ends no value", `{"msg":"say \"hi","level":"warn"}`, severity.Warning},
		levelCase{"a key inside a value is no key after a quote", `x "a level=error" level=warn`, severity.Warning},
		levelCase{"a value that is never closed holds no key", `x "level=error`, severity.Error},
		levelCase{"on purpose: the value of another field is no level", `{"a":"level","b":"info"}`, unknown},
		levelCase{"a key name alone in a string", `{"level"}`, unknown},
		levelCase{"a late key beats a quoted one", `{"m":"level=error"}` + padTo(300, `level=info`), severity.Info},
	)

	// The whole value names the step, not its first word.
	cases = append(cases,
		levelCase{"a value that starts with a step", `{"level":"error-free","severity":"info"}`, severity.Info},
		levelCase{"a value that starts with a step, alone", `{"level":"error-free"}`, unknown},
		levelCase{"a logfmt value that starts with a step", "level=error-free msg=x", unknown},
		levelCase{"a value of two words", `{"level":"error free"}`, unknown},
		levelCase{"a quoted logfmt value of two words", `level="error free" msg=x`, unknown},
		levelCase{"a value that starts with a step, then a key", "level=error-free severity=warn", severity.Warning},
		levelCase{"a value then a comma", "level=error,msg=x", severity.Error},
		levelCase{"a value then a brace", `{level=error}`, severity.Error},
		levelCase{"a value then a newline", "level=error\n", severity.Error},
		levelCase{"a value at the end of the line", `ts=1 level=error`, severity.Error},
		levelCase{"a quoted value that is never closed", `ts=1 level="error`, severity.Error},
		levelCase{"a value with a colon after it", "level=error: x", unknown},
		levelCase{"a skipped value is not read as a word", "level=warning-ish", unknown},
	)

	// Keyed values with escapes.
	cases = append(cases,
		levelCase{"a coloured logfmt value after a word", "INFO level=\x1b[31mERROR\x1b[0m", severity.Error},
		levelCase{"a coloured logfmt value", "level=\x1b[31mERROR\x1b[0m msg=x", severity.Error},
		levelCase{"a coloured json value", `{"level":"` + "\x1b[31merror\x1b[0m" + `","msg":"x"}`, severity.Error},
		levelCase{"a coloured quoted logfmt value", "level=\"\x1b[1;31mfatal\x1b[0m\" x", severity.Fatal},
		levelCase{"a coloured value that is no step", "INFO level=\x1b[31mnope\x1b[0m", severity.Info},
		levelCase{"an escape between the equals sign and a quote", "level=\x1b[31m\"error\"", severity.Error},
	)

	// Precedence.
	cases = append(cases,
		levelCase{"klog before a key", "W1221 10:00:00.1 1 a.go:1] level=error", severity.Warning},
		levelCase{"a key before a word, though the word is first", "ERROR something level=info", severity.Info},
		levelCase{"a key before a word, though the word is first, json", `{"msg":"ERROR","level":"debug"}`, severity.Debug},
		levelCase{"the first key that names a step", "level=5 severity=error lvl=info", severity.Error},
		levelCase{"the first key, with the second after byte 256", "level=info " + padTo(300, "level=error"), severity.Info},
		levelCase{"a key after byte 256 beats a word", "ERROR " + padTo(300, "lvl=debug"), severity.Debug},
		levelCase{"a key at byte 5000", "x " + strings.Repeat("a ", 2500) + "level=warn", severity.Warning},
		levelCase{"a key that is the last bytes", padTo(1000, `"level":"fatal"`), severity.Fatal},
	)

	// The klog prefix needs a date that exists and a time.
	cases = append(cases,
		levelCase{"klog month 0 and day 0", "E0000 deadbeef level=info", severity.Info},
		levelCase{"klog month 0", "E0021 10:00:00 x", unknown},
		levelCase{"klog month 13", "E1321 10:00:00 x", unknown},
		levelCase{"klog day 0", "E1200 10:00:00 x", unknown},
		levelCase{"klog day 32", "E1232 10:00:00 x", unknown},
		levelCase{"klog month 12 day 31", "E1231 10:00:00 x", severity.Error},
		levelCase{"klog month 1 day 1", "F0101 00:00:00 x", severity.Fatal},
		levelCase{"klog with no time", "E1221 deadbeef", unknown},
		levelCase{"klog with a short time", "E1221 10:00 x", unknown},
		levelCase{"klog with a time of letters", "E1221 ab:cd:ef x", unknown},
		levelCase{"klog with no time, then a key", "E1221 deadbeef level=info", severity.Info},
		levelCase{"klog too short", "E1221 10:00:0", unknown},
	)

	// Other formats. Each is decided: a step is read only from a word that names it.
	cases = append(cases,
		levelCase{"pino and bunyan numeric levels are not read", `{"level":30,"time":1,"msg":"x"}`, unknown},
		levelCase{"a numeric level in logfmt is not read", "level=50 msg=x", unknown},
		levelCase{"a numeric level, then a word key", `{"level":50,"severity":"warn"}`, severity.Warning},
		levelCase{"a numeric level, then a word", `{"level":50,"msg":"ERROR"}`, severity.Error},
		levelCase{"severity in capitals", `{"severity":"ERROR","message":"x"}`, severity.Error},
		levelCase{"on purpose: eror is how log15 writes error", "t=1 lvl=eror msg=x", severity.Error},
		levelCase{"lvl in json", `{"lvl":"warn"}`, severity.Warning},
		levelCase{"@level in json", `{"@level":"info","@message":"x"}`, severity.Info},
		levelCase{"@level in logfmt", "@level=debug", severity.Debug},
		levelCase{"syslog priority is not read", "<3>failed to start", unknown},
		levelCase{"syslog priority, then a word", "<3>ERROR failed to start", severity.Error},
		levelCase{"a counter named errors", "errors=0", unknown},
		levelCase{"json error null", `{"error":null}`, unknown},
		levelCase{"json error null, then a level", `{"error":null,"level":"info"}`, severity.Info},
		levelCase{"json error string", `{"error":"timeout"}`, unknown},
		levelCase{"json error object", `{"error":{"code":5},"msg":"x"}`, unknown},
		levelCase{"json spaced error key", `{"error" : null}`, unknown},
		levelCase{"logfmt error key", `msg=x error="connection refused"`, unknown},
	)

	// ANSI escapes.
	cases = append(cases,
		levelCase{"coloured word", "\x1b[31mERROR\x1b[0m failed", severity.Error},
		levelCase{"coloured word with two codes", "\x1b[1;33m WARN \x1b[0m x", severity.Warning},
		levelCase{"coloured word after a timestamp", "\x1b[90m2024-01-01\x1b[0m \x1b[36mINFO\x1b[0m started", severity.Info},
		levelCase{"coloured json value, one code", `{"level":"` + "\x1b[31m" + `error"}`, severity.Error},
		levelCase{"on purpose: a word that changes color is one word", "ERR\x1b[0mOR", severity.Error},
		levelCase{"only escapes", "\x1b[0m\x1b[31m\x1b[1;4m", unknown},
		levelCase{"a truncated escape", "\x1b[3", unknown},
		levelCase{"a lone escape", "\x1b", unknown},
		levelCase{"an escape that is not a code breaks the word", "\x1bXERROR", unknown},
		levelCase{"a lone escape before a word", "\x1b ERROR", severity.Error},
	)

	// Bytes that are not text.
	cases = append(cases,
		levelCase{"nul bytes", "\x00\x00\x00", unknown},
		levelCase{"bytes that are not UTF-8", "\xff\xfe ERROR \xff", severity.Error},
		levelCase{"a non-ASCII byte breaks a word", "éERROR", severity.Error},
	)

	// What severity.Detect does not read, and some of what it gets wrong.
	cases = append(cases,
		levelCase{"nginx", "2027/01/01 17:19:02 [crit] 29#29: accept() failed", severity.Fatal},
		levelCase{".NET", "crit: Shop.Worker[0]", severity.Fatal},
		levelCase{"zerolog on a console", "5:19PM WRN slow query", severity.Warning},
		levelCase{"Serilog", "[17:19:02 INF] Now listening on: http://[::]:80", severity.Info},
		levelCase{"Serilog in json", `{"@t":"2027-01-01T17:19:02Z","@mt":"x","@l":"Information"}`, severity.Info},
		levelCase{"an OpenTelemetry field", `{"SeverityText":"WARN","Body":"x"}`, severity.Warning},
		levelCase{"a word before the message", `INFO done msg="no error"`, severity.Info},
		levelCase{"padded", `{"level":"INFO ","msg":"x"}`, severity.Info},
		levelCase{"a level of another object", `{"alert":{"level":"error"},"level":"info"}`, severity.Info},
		levelCase{"a path", "GET /error 200", unknown},
		levelCase{"a file", "opened error.log", unknown},
		levelCase{"a longer name", "error-free", unknown},
		levelCase{"the query of a path", "GET /logs?level=error 200", unknown},
		levelCase{"json that breaks off", `{"msg":"x","level":"error","stack":"main.main()`, severity.Error},
		levelCase{"the level of an access log comes from the status",
			`192.0.2.10 - - [01/Jan/2027:17:19:02 +0000] "GET /error HTTP/1.1" 200 5`, severity.Info},
	)
	return cases
}

func TestLevel(t *testing.T) {
	for _, tc := range levelCases() {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := read(tc.line)
			require.Equal(t, tc.want, r.Level, "%q", tc.line)
		})
	}
}
