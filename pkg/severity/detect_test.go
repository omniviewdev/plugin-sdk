package severity_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// unknown is what Detect returns when it is unsure: the zero value.
const unknown severity.Severity = ""

type detectCase struct {
	name string
	line string
	want severity.Severity
}

// wordSteps are the bare words Detect reads, with the step each names.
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

func detectCases() []detectCase {
	var cases []detectCase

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
			detectCase{"klog " + tc.prefix, tc.prefix + "1221 10:00:00.123456       1 main.go:10] a message", tc.want},
			detectCase{"klog " + tc.prefix + " with no message", tc.prefix + "0102 23:59:59.000001", tc.want},
		)
	}
	cases = append(cases,
		detectCase{"klog prefix wins over a word", "I1221 10:00:00.1 1 a.go:1] ERROR returned", severity.Info},
		detectCase{"klog prefix wins over a level key", "E1221 10:00:00.1 1 a.go:1] level=debug", severity.Error},
		detectCase{"klog after an escape", "\x1b[32mI1221 10:00:00.123456 1 a.go:1] ok", severity.Info},
		detectCase{"klog letter without the date is no prefix", "I am here", unknown},
		detectCase{"klog letter with three digits is no prefix", "E122 10:00:00 x", unknown},
		detectCase{"klog letter with a long number is no prefix", "E12210 10:00:00 x", unknown},
		detectCase{"klog letter then digits then a letter", "E1221x 10:00:00 x", unknown},
		detectCase{"klog lower case is no prefix", "e1221 10:00:00 x", unknown},
		detectCase{"klog letter that is not a level", "D1221 10:00:00 x", unknown},
		detectCase{"klog prefix that is not at the start", "x E1221 10:00:00 x", unknown},
	)

	for _, tc := range wordSteps() {
		title := strings.ToUpper(tc.word[:1]) + tc.word[1:]
		for _, form := range []string{strings.ToLower(tc.word), strings.ToUpper(tc.word), title} {
			cases = append(cases,
				detectCase{"word " + form, "2024-01-01T00:00:00Z " + form + " something happened", tc.step},
				detectCase{"bracketed " + form, "[" + form + "] something happened", tc.step},
				detectCase{"word at the start " + form, form + ": something happened", tc.step},
				detectCase{"word at the end " + form, "something happened " + form, tc.step},
			)
		}
		cases = append(cases,
			detectCase{"word inside a longer word " + tc.word, "prefix" + tc.word + " and " + tc.word + "suffix", unknown},
			detectCase{"word with a digit " + tc.word, tc.word + "1 and 2" + tc.word, unknown},
			detectCase{"word with an underscore " + tc.word, "the_" + tc.word + " and " + tc.word + "_code", unknown},
			detectCase{"word that is a key " + tc.word, tc.word + "=timeout " + tc.word + ` ="x"`, unknown},
		)
	}

	cases = append(cases,
		detectCase{"first word wins", "ERROR retrying after WARN", severity.Error},
		detectCase{"first word wins over a louder one", "INFO: the user reported a fatal error", severity.Info},
		detectCase{"a word that is not a level, then one", "request done debug", severity.Debug},
		detectCase{"errors=0", "errors=0 warnings=0", unknown},
		detectCase{"plural words", "3 errors and 2 warnings", unknown},
		detectCase{"notice is not a bare word", "NOTICE something", unknown},
		detectCase{"err is not a bare word", "err something", unknown},
		detectCase{"crit is not a bare word", "crit something", unknown},
		detectCase{"nothing to say", "GET /healthz 200 3ms", unknown},
		detectCase{"empty", "", unknown},
		detectCase{"one byte", "x", unknown},
	)

	// The first 256 bytes.
	cases = append(cases,
		detectCase{"word that ends at byte 256", padTo(256, "ERROR"), severity.Error},
		detectCase{"word that ends at byte 257", padTo(257, "ERROR"), unknown},
		detectCase{"word after byte 256", padTo(300, "ERROR"), unknown},
		detectCase{"json key after byte 256", padTo(300, `"level":"warn"`), severity.Warning},
		detectCase{"logfmt key after byte 256", padTo(300, "level=error"), severity.Error},
		detectCase{"a word before byte 256 and a key after it", "INFO " + padTo(300, `{"severity":"fatal"}`), severity.Fatal},
	)

	// A JSON level key and a logfmt level key, anywhere.
	for _, key := range []string{"level", "lvl", "severity", "LEVEL", "Severity"} {
		cases = append(cases,
			detectCase{"json " + key, `{"ts":1,"` + key + `":"error","msg":"x"}`, severity.Error},
			detectCase{"json spaced " + key, `{"` + key + `" : "debug"}`, severity.Debug},
			detectCase{"logfmt " + key, `ts=1 ` + key + `=warn msg=x`, severity.Warning},
			detectCase{"logfmt quoted " + key, `ts=1 ` + key + `="info" msg=x`, severity.Info},
			detectCase{"logfmt at the end " + key, `ts=1 msg=x ` + key + `=trace`, severity.Trace},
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
			detectCase{"json value " + tc.value, `{"level":"` + tc.value + `"}`, tc.want},
			detectCase{"logfmt value " + tc.value, "level=" + tc.value + " msg=x", tc.want},
		)
	}
	cases = append(cases,
		detectCase{"the key wins over a word before it", `{"msg":"the error was handled","level":"info"}`, severity.Info},
		detectCase{"the key wins over a word in the message", "INFO config level=debug", severity.Debug},
		detectCase{"the first key wins", `{"level":"warn","severity":"error"}`, severity.Warning},
		detectCase{"a key with a value that is no level falls to the word", "ERROR level=5", severity.Error},
		detectCase{"a key with a number", `{"level":30,"msg":"x"}`, unknown},
		detectCase{"a key with a value that is not a level", "level=verbose msg=x", unknown},
		detectCase{"a key with a longer value", "level=errors msg=x", unknown},
		detectCase{"a key with an empty value", "level= msg=x", unknown},
		detectCase{"a key with no value", "level", unknown},
		detectCase{"a key that ends the line on a quote", `"level":"`, unknown},
		detectCase{"loglevel is another key, its value is a word", "loglevel=error", severity.Error},
		detectCase{"log_level is another key, its value is not a bare word", "log_level=notice", unknown},
		detectCase{"a key name in a value", "msg=level level2=5", unknown},
		detectCase{"a value after a space", "level = error", severity.Error},
		detectCase{"a number in the value", "level=error2", unknown},
	)

	// Text inside a value is not a key. The real key wins, whatever is quoted before it.
	cases = append(cases,
		detectCase{"a key inside a json value", `{"msg":"user supplied level=error","level":"info"}`, severity.Info},
		detectCase{"a quoted key inside a json value", `{"msg":"x \"level\":\"error\" y","level":"info"}`, severity.Info},
		detectCase{"a key inside a logfmt value", `msg="user supplied level=error" level=info`, severity.Info},
		detectCase{"a key inside a value, and no real key", `{"msg":"user supplied level=5"}`, unknown},
		detectCase{"a key inside a value, the word is read", `{"msg":"user supplied level=error"}`, severity.Error},
		detectCase{"an escaped backslash ends no value", `{"msg":"a\\","level":"warn"}`, severity.Warning},
		detectCase{"an escaped quote ends no value", `{"msg":"say \"hi","level":"warn"}`, severity.Warning},
		detectCase{"a key inside a value is no key after a quote", `x "a level=error" level=warn`, severity.Warning},
		detectCase{"a value that is never closed holds no key", `x "level=error`, severity.Error},
		detectCase{"a key name as a value is no key", `{"a":"level","b":"info"}`, severity.Info},
		detectCase{"a key name alone in a string", `{"level"}`, unknown},
		detectCase{"a late key beats a quoted one", `{"m":"level=error"}` + padTo(300, `level=info`), severity.Info},
	)

	// The whole value names the step, not its first word.
	cases = append(cases,
		detectCase{"a value that starts with a step", `{"level":"error-free","severity":"info"}`, severity.Info},
		detectCase{"a value that starts with a step, alone", `{"level":"error-free"}`, unknown},
		detectCase{"a logfmt value that starts with a step", "level=error-free msg=x", unknown},
		detectCase{"a value of two words", `{"level":"error free"}`, unknown},
		detectCase{"a quoted logfmt value of two words", `level="error free" msg=x`, unknown},
		detectCase{"a value that starts with a step, then a key", "level=error-free severity=warn", severity.Warning},
		detectCase{"a value then a comma", "level=error,msg=x", severity.Error},
		detectCase{"a value then a brace", `{level=error}`, severity.Error},
		detectCase{"a value then a newline", "level=error\n", severity.Error},
		detectCase{"a value at the end of the line", `ts=1 level=error`, severity.Error},
		detectCase{"a quoted value that is never closed", `ts=1 level="error`, severity.Error},
		detectCase{"a value with a colon after it", "level=error: x", unknown},
		detectCase{"a skipped value is not read as a word", "level=warning-ish", unknown},
	)

	// Keyed values with escapes.
	cases = append(cases,
		detectCase{"a coloured logfmt value after a word", "INFO level=\x1b[31mERROR\x1b[0m", severity.Error},
		detectCase{"a coloured logfmt value", "level=\x1b[31mERROR\x1b[0m msg=x", severity.Error},
		detectCase{"a coloured json value", `{"level":"` + "\x1b[31merror\x1b[0m" + `","msg":"x"}`, severity.Error},
		detectCase{"a coloured quoted logfmt value", "level=\"\x1b[1;31mfatal\x1b[0m\" x", severity.Fatal},
		detectCase{"a coloured value that is no step", "INFO level=\x1b[31mnope\x1b[0m", severity.Info},
		detectCase{"an escape between the equals sign and a quote", "level=\x1b[31m\"error\"", severity.Error},
	)

	// Precedence.
	cases = append(cases,
		detectCase{"klog before a key", "W1221 10:00:00.1 1 a.go:1] level=error", severity.Warning},
		detectCase{"a key before a word, though the word is first", "ERROR something level=info", severity.Info},
		detectCase{"a key before a word, though the word is first, json", `{"msg":"ERROR","level":"debug"}`, severity.Debug},
		detectCase{"the first key that names a step", "level=5 severity=error lvl=info", severity.Error},
		detectCase{"the first key, with the second after byte 256", "level=info " + padTo(300, "level=error"), severity.Info},
		detectCase{"a key after byte 256 beats a word", "ERROR " + padTo(300, "lvl=debug"), severity.Debug},
		detectCase{"a key at byte 5000", "x " + strings.Repeat("a ", 2500) + "level=warn", severity.Warning},
		detectCase{"a key that is the last bytes", padTo(1000, `"level":"fatal"`), severity.Fatal},
	)

	// The klog prefix needs a date that exists and a time.
	cases = append(cases,
		detectCase{"klog month 0 and day 0", "E0000 deadbeef level=info", severity.Info},
		detectCase{"klog month 0", "E0021 10:00:00 x", unknown},
		detectCase{"klog month 13", "E1321 10:00:00 x", unknown},
		detectCase{"klog day 0", "E1200 10:00:00 x", unknown},
		detectCase{"klog day 32", "E1232 10:00:00 x", unknown},
		detectCase{"klog month 12 day 31", "E1231 10:00:00 x", severity.Error},
		detectCase{"klog month 1 day 1", "F0101 00:00:00 x", severity.Fatal},
		detectCase{"klog with no time", "E1221 deadbeef", unknown},
		detectCase{"klog with a short time", "E1221 10:00 x", unknown},
		detectCase{"klog with a time of letters", "E1221 ab:cd:ef x", unknown},
		detectCase{"klog with no time, then a key", "E1221 deadbeef level=info", severity.Info},
		detectCase{"klog too short", "E1221 10:00:0", unknown},
	)

	// Other formats. Each is decided: a step is read only from a word that names it.
	cases = append(cases,
		detectCase{"pino and bunyan numeric levels are not read", `{"level":30,"time":1,"msg":"x"}`, unknown},
		detectCase{"a numeric level in logfmt is not read", "level=50 msg=x", unknown},
		detectCase{"a numeric level, then a word key", `{"level":50,"severity":"warn"}`, severity.Warning},
		detectCase{"a numeric level, then a word", `{"level":50,"msg":"ERROR"}`, severity.Error},
		detectCase{"severity in capitals", `{"severity":"ERROR","message":"x"}`, severity.Error},
		detectCase{"lvl in logfmt", "t=1 lvl=eror msg=x", unknown},
		detectCase{"lvl in json", `{"lvl":"warn"}`, severity.Warning},
		detectCase{"@level in json", `{"@level":"info","@message":"x"}`, severity.Info},
		detectCase{"@level in logfmt", "@level=debug", severity.Debug},
		detectCase{"syslog priority is not read", "<3>failed to start", unknown},
		detectCase{"syslog priority, then a word", "<3>ERROR failed to start", severity.Error},
		detectCase{"a counter named errors", "errors=0", unknown},
		detectCase{"json error null", `{"error":null}`, unknown},
		detectCase{"json error null, then a level", `{"error":null,"level":"info"}`, severity.Info},
		detectCase{"json error string", `{"error":"timeout"}`, unknown},
		detectCase{"json error object", `{"error":{"code":5},"msg":"x"}`, unknown},
		detectCase{"json spaced error key", `{"error" : null}`, unknown},
		detectCase{"logfmt error key", `msg=x error="connection refused"`, unknown},
	)

	// ANSI escapes.
	cases = append(cases,
		detectCase{"coloured word", "\x1b[31mERROR\x1b[0m failed", severity.Error},
		detectCase{"coloured word with two codes", "\x1b[1;33m WARN \x1b[0m x", severity.Warning},
		detectCase{"coloured word after a timestamp", "\x1b[90m2024-01-01\x1b[0m \x1b[36mINFO\x1b[0m started", severity.Info},
		detectCase{"coloured json value, one code", `{"level":"` + "\x1b[31m" + `error"}`, severity.Error},
		detectCase{"escape in a word", "ERR\x1b[0mOR", unknown},
		detectCase{"only escapes", "\x1b[0m\x1b[31m\x1b[1;4m", unknown},
		detectCase{"a truncated escape", "\x1b[3", unknown},
		detectCase{"a lone escape", "\x1b", unknown},
		detectCase{"an escape that is not a code breaks the word", "\x1bXERROR", unknown},
		detectCase{"a lone escape before a word", "\x1b ERROR", severity.Error},
	)

	// Bytes that are not text.
	cases = append(cases,
		detectCase{"nul bytes", "\x00\x00\x00", unknown},
		detectCase{"bytes that are not UTF-8", "\xff\xfe ERROR \xff", severity.Error},
		detectCase{"a non-ASCII byte breaks a word", "éERROR", severity.Error},
	)
	return cases
}

func TestDetect(t *testing.T) {
	for _, tc := range detectCases() {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, severity.Detect([]byte(tc.line)), "%q", tc.line)
		})
	}
}

// What Detect returns is a step of the scale or unknown, and never other text.
func TestDetectReturnsAStepOrUnknown(t *testing.T) {
	for _, tc := range detectCases() {
		got := severity.Detect([]byte(tc.line))
		require.True(t, got == unknown || got.Valid(), "%q gave %q", tc.line, got)
	}
}

func TestDetectAllocatesNothing(t *testing.T) {
	for _, tc := range detectCases() {
		line := []byte(tc.line)
		allocs := testing.AllocsPerRun(20, func() { _ = severity.Detect(line) })
		require.Zero(t, allocs, "%s: %q", tc.name, tc.line)
	}
}

// A caller keeps the line: Detect only reads it.
func TestDetectDoesNotChangeTheLine(t *testing.T) {
	for _, tc := range detectCases() {
		line := []byte(tc.line)
		severity.Detect(line)
		require.Equal(t, tc.line, string(line), tc.name)
	}
}

// A nil line is an empty one.
func TestDetectOfNilIsUnknown(t *testing.T) {
	require.Equal(t, unknown, severity.Detect(nil))
}
