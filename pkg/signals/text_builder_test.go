package signals_test

import (
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// A builder repairs what Validate refuses, so that a provider that makes its frames with one never sees a refusal for
// the characters of a text: each control or format character becomes U+FFFD, and the frame says so with CauseUTF8.
func TestTheBuilderReplacesUnsafeCharactersAndSaysSo(t *testing.T) {
	for _, bad := range unsafeCharacters() {
		t.Run(bad.name, func(t *testing.T) {
			text := "a" + bad.text + "b"
			frame, err := seriesWith(func(s *signals.SeriesSpec) {
				s.Signal = "cpu" + bad.text + "x"
				s.Display = text
				s.Labels = []signals.Label{{Key: "k" + bad.text, Value: text}}
				s.Source = signals.Source{PluginID: testPlugin, ConnectionID: text, Native: true}
			})
			require.NoError(t, err)
			require.NoError(t, frame.Validate(nil), "what a builder makes, Validate accepts")
			require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated)

			value := frame.Fields[1]
			for _, made := range []string{
				value.Name, value.Display, value.Labels[0].Key, value.Labels[0].Value, frame.Meta.Source.ConnectionID,
			} {
				require.NotContains(t, made, bad.text)
				require.Contains(t, made, "\uFFFD")
				require.Negative(t, strings.IndexFunc(made, func(r rune) bool {
					return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
				}))
			}
			require.True(t, strings.HasPrefix(value.Display, "a\uFFFD"), "%q", value.Display)
			require.True(t, strings.HasSuffix(value.Display, "b"), "%q", value.Display)
		})
	}
}

func TestTheBuilderReplacesEachUnsafeCharacterByOneU_FFFD(t *testing.T) {
	frame, err := seriesWith(func(s *signals.SeriesSpec) {
		s.Display = "a\u202eb\x00c\u200d\u200dd\x1b[0m"
	})
	require.NoError(t, err)
	require.Equal(t, "a\uFFFDb\uFFFDc\uFFFD\uFFFDd\uFFFD[0m", frame.Fields[1].Display)
}

func TestTheBuilderKeepsPlainTextAsItIs(t *testing.T) {
	for _, text := range plainTexts() {
		frame, err := seriesWith(func(s *signals.SeriesSpec) {
			s.Display = text
			s.Labels = []signals.Label{{Key: "k", Value: text}}
		})
		require.NoError(t, err)
		require.Equal(t, signals.Truncation{}, frame.Meta.Truncated, "%q", text)
		require.Equal(t, text, frame.Fields[1].Display)
		require.Equal(t, text, frame.Fields[1].Labels[0].Value)
	}
}

func TestTheMessageOfAFrameWithNoDataIsRepaired(t *testing.T) {
	for _, bad := range unsafeCharacters() {
		frame := signals.NoData(signals.KindLogs, signals.StatusFailed, "gone"+bad.text+"away")
		require.NoError(t, frame.Validate(nil), bad.name)
		require.NotContains(t, frame.Meta.Message, bad.text, bad.name)
		require.Contains(t, frame.Meta.Message, "\uFFFD", bad.name)
		require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated, bad.name)
	}
}

// Two ids that differ only by what a repair replaces are one id afterwards, and a host that names a source by its id
// would take the two for one. The builder refuses the second, as it refuses any source that it cannot represent, and
// the caller drops that source.
func TestTwoLogSourceIdsThatAreOneAfterRepairAreNotBothAdded(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second string
	}{
		{"two repaired", "api-1/a\x00b", "api-1/a\u200bb"},
		{"the second repaired", "api-1/a\uFFFDb", "api-1/a\x00b"},
		{"the first repaired", "api-1/a\x00b", "api-1/a\uFFFDb"},
		{"not UTF-8", "api-1/a\xffb", "api-1/a\u202eb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := signals.NewLogs(signals.LogsSpec{})
			subject, err := b.AddSubject(testPlugin, resource("api-1"))
			require.NoError(t, err)
			first, err := b.AddSource(tc.first, subject, true)
			require.NoError(t, err)
			_, err = b.AddSource(tc.second, subject, true)
			requireRule(t, err, signals.RuleSourceEntry)
			b.Line(signals.Line{Source: first, Time: testStart, Body: []byte("line")})
			frame, err := b.Frame()
			require.NoError(t, err, "a refused source is dropped and the frame is not refused")
			require.Len(t, frame.Meta.Sources, 1)
			require.NoError(t, frame.Validate(nil))
		})
	}
}

func TestSourceIdsThatNeededNoRepairAreNotHeldToBeUnique(t *testing.T) {
	b := signals.NewLogs(signals.LogsSpec{})
	subject, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	_, err = b.AddSource("api-1/main", subject, true)
	require.NoError(t, err)
	_, err = b.AddSource("api-1/main", subject, false)
	require.NoError(t, err, "a repeat that the repair did not make is as it was before")
}

func TestTheTextOfALogSourceIsRepaired(t *testing.T) {
	for _, bad := range unsafeCharacters() {
		b := signals.NewLogs(signals.LogsSpec{})
		subject, err := b.AddSubject(testPlugin, resource("api-1"))
		require.NoError(t, err)
		n, err := b.AddSource("api-1/"+bad.text, subject, true, signals.Label{Key: "k" + bad.text, Value: "v" + bad.text})
		require.NoError(t, err, bad.name)
		b.Line(signals.Line{Source: n, Time: testStart, Body: []byte("line" + bad.text + "kept")})
		frame, err := b.Frame()
		require.NoError(t, err)
		require.NoError(t, frame.Validate(nil), bad.name)
		entry := frame.Meta.Sources[0]
		require.NotContains(t, entry.ID, bad.text, bad.name)
		require.NotContains(t, entry.Labels[0].Key, bad.text, bad.name)
		require.NotContains(t, entry.Labels[0].Value, bad.text, bad.name)
		require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated, bad.name)
		body := stringsOfField(&frame.Fields[logsBody], 1)[0]
		want, _, _ := signals.CapLogBody([]byte("line"+bad.text+"kept"), signals.MaxLogBodyBytes)
		require.Equal(t, string(want), body, "a log body is held to the log body rule, which keeps a tab and a colour")
	}
}
