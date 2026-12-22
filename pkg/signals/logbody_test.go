package signals_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The log body rule is checked where a frame is admitted, whoever made the frame: a plugin that does not use the
// builder, and puts a clipboard write in a body by hand, is refused.

const logReplacement = "\uFFFD"

// logWithBody is the logs frame of logsBase with the body of row 1 set to body, by hand.
func logWithBody(body string) func(testing.TB) signals.Frame {
	return with(logsBase, func(f *signals.Frame) {
		bodies := stringsOfField(&f.Fields[logsBody], f.Rows)
		bodies[1] = body
		setStrings(&f.Fields[logsBody], bodies...)
	})
}

func TestAFrameWhoseLogBodyBreaksTheRuleIsRefusedWithoutEchoingIt(t *testing.T) {
	for name, body := range map[string]string{
		"a clipboard write":                "x\x1b]52;c;SECRETSECRET\x07",
		"a title":                          "\x1b]0;SECRETSECRET\x07",
		"a link":                           "\x1b]8;;http://SECRETSECRET\x1b\\t\x1b]8;;\x1b\\",
		"a cursor move":                    "a\x1b[2Kb",
		"a lone escape":                    "a\x1b",
		"a conceal":                        "\x1b[8mSECRETSECRET",
		"a blink":                          "\x1b[5mx",
		"a reverse":                        "\x1b[7mx",
		"a colour with a colon":            "\x1b[38:2::1:2:3mx",
		"a colour that is not finished":    "\x1b[31",
		"a colour of 17 parameters":        "\x1b[" + strings.Repeat(";", 16) + "m",
		"a colour of more than 32 bytes":   "\x1b[" + strings.Repeat("1;", 15) + "1m",
		"a NUL":                            "a\x00b",
		"a bell":                           "a\x07b",
		"a carriage return":                "50%\r100%",
		"a vertical tab":                   "a\vb",
		"a form feed":                      "a\fb",
		"DEL":                              "a\x7fb",
		"a C1 control":                     "a\u0085b",
		"a string terminator of C1":        "a\u009cb",
		"a zero-width space":               "a\u200bb",
		"a zero-width joiner":              "a\u200db",
		"a right-to-left override":         "a\u202eb",
		"a left-to-right isolate":          "a\u2066b",
		"a soft hyphen":                    "a\u00adb",
		"a byte order mark":                "\ufeffa",
		"a tag character":                  "a\U000E0041b",
		"a line separator":                 "a\u2028b",
		"a paragraph separator":            "a\u2029b",
		"a byte that is not UTF-8":         "ok\xff",
		"a truncated character":            "ok\xe2\x82",
		"an overlong NUL":                  "a\xc0\x80b",
		"a surrogate":                      "a\xed\xa0\x80b",
		"a body whose last byte is escape": "SECRETSECRET\x1b",
	} {
		t.Run(name, func(t *testing.T) {
			refusal := requireRefusal(t, logWithBody(body)(t).Validate(nil), signals.RuleLogBody)
			require.Equal(t, "body", refusal.Field)
			require.Equal(t, 1, refusal.Row)
			require.NotEmpty(t, refusal.Detail)
			require.NotContains(t, refusal.Error(), "SECRET")
			require.NotContains(t, refusal.Error(), "\x1b")
		})
	}
}

func TestAFrameWhoseLogBodiesKeepTheRuleIsAdmitted(t *testing.T) {
	for name, body := range map[string]string{
		"nothing":                 "",
		"plain text":              "GET /api 200 ok",
		"text of many scripts":    "héllo 日本語 Привет 🙂",
		"a tab":                   "a\tb",
		"a reset":                 "\x1b[0m",
		"an empty colour":         "\x1b[m",
		"a bold red":              "\x1b[1;31mred\x1b[0m",
		"a bright background":     "\x1b[1;4;93;104mx",
		"a 256 colour":            "\x1b[38;5;196mx\x1b[48;5;0mx",
		"a true colour":           "\x1b[38;2;255;128;0mx\x1b[48;2;0;0;0mx",
		"a colour with a tail":    "\x1b[38;5;1;4mx",
		"the replacement":         logReplacement + "x",
		"a colour of 15 params":   "\x1b[" + strings.Repeat("1;", 14) + "1m",
		"a no-break space (Zs)":   "a\u00a0b",
		"a non-ASCII punctuation": "a\u2026b",
	} {
		t.Run(name, func(t *testing.T) { require.NoError(t, logWithBody(body)(t).Validate(nil)) })
	}
}

// The client of a provider checks a response with Validate, so a log body that breaks the rule is refused there.
func TestAResponseWhoseLogBodyBreaksTheRuleIsRefusedWhereTheClientChecksIt(t *testing.T) {
	response := signals.QueryResponse{Frames: []signals.Frame{logWithBody("x\x1b]52;c;aGk=\x07")(t)}}
	refusal := requireRefusal(t, response.Validate(), signals.RuleLogBody)
	require.Equal(t, "body", refusal.Field)
}

// Only the body column of a logs frame is held to the rule: the other texts of a frame have their own rules, and the
// reason of an event, which is not a log body, is checked for its length.
func TestOnlyTheBodyOfALogsFrameIsHeldToTheBodyRule(t *testing.T) {
	frame := eventsFrame(t, 20)
	reasons := stringsOfField(&frame.Fields[eventsReason], frame.Rows)
	reasons[0] = "restarted\x1b[8m"
	setStrings(&frame.Fields[eventsReason], reasons...)
	require.NoError(t, frame.Validate(nil))
}

// The cleaner and the check are one function: whatever the cleaner makes, the frame is admitted with it, and what the
// cleaner changes, the check refuses.
func TestWhatTheCleanerMakesIsAdmittedAndWhatItChangedWasRefused(t *testing.T) {
	for _, text := range hostileBodies() {
		body, repaired, _ := signals.CapLogBody([]byte(text), signals.MaxLogBodyBytes)
		require.Equal(t, len(body), signals.LogBodyChange(body), "%q", text)
		require.NoError(t, logWithBody(string(body))(t).Validate(nil), "%q", text)
		refused := logWithBody(text)(t).Validate(nil)
		if repaired {
			_ = requireRefusal(t, refused, signals.RuleLogBody)
		} else {
			require.NoError(t, refused, "%q", text)
			require.Equal(t, text, string(body))
		}
	}
}

func hostileBodies() []string {
	return []string{
		"", "plain", "a\tb", "\x1b[31mred\x1b[0m", "x\x1b]52;c;aGk=\x07", "\x1b[8mx", "\x1b[38:2::1:2:3mx",
		"a\x00\x01\x7f\u0085",
		"a\u200d\u202e\u2028\ufeff\U000E0041", "\xff\xfe\xc3", "\x1b", "\x1b[", "\x1b[3", "\x1b[38;5m", "\x1b[1;38;5;300m",
		strings.Repeat("\x1b[1m", 10) + "\x1b[8m", strings.Repeat("é", 50) + "\xe2\x82",
	}
}

func FuzzLogBodyCleanerAgainstValidate(f *testing.F) {
	for _, seed := range hostileBodies() {
		f.Add([]byte(seed), uint8(0))
	}
	f.Add([]byte(strings.Repeat("a", 200)+"\x1b[1;31m"+strings.Repeat("\x00", 20)), uint8(3))
	f.Fuzz(func(t *testing.T, text []byte, limitChoice uint8) {
		limit := signals.MaxLogSGRBytes + int(limitChoice)%200
		body, repaired, cut := signals.CapLogBody(text, limit)
		require.LessOrEqual(t, len(body), limit)
		require.Equal(t, len(body), signals.LogBodyChange(body), "the cleaner made a body that the check refuses")
		if !repaired && !cut {
			require.Equal(t, string(text), string(body))
		}
		require.NoError(t, logWithBody(string(body))(t).Validate(nil))

		// The check refuses exactly what the cleaner would change.
		whole := logWithBody(string(text))(t).Validate(nil)
		if signals.LogBodyChange(text) == len(text) && len(text) <= signals.MaxLogBodyBytes {
			require.NoError(t, whole)
		} else if len(text) <= signals.MaxLogBodyBytes {
			_ = requireRefusal(t, whole, signals.RuleLogBody)
		}
	})
}
