package signals_test

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// FuzzBuilderText feeds text of any bytes to every place that the builder repairs: the name, the display name, the
// labels and the source's text. Whatever it gets, the builder either refuses with an *Error or makes a frame that
// Validate accepts, whose every text is UTF-8 with no control or format character, which says CauseUTF8 exactly when it
// repaired some, and that a second build of the repaired text leaves as it is. The seeds run with the plain tests.
func FuzzBuilderText(f *testing.F) {
	for _, seed := range []string{
		"", "cpu", "cpu_usage", "ünïcode ✓ 日本語", "\xff", "a\xffb", "\xc3\x28", "\xe2\x82", "\xf0\x9f\x92", "\xed\xa0\x80",
		"\xc0\xaf", "\uFFFD", "tail\xe2", "\x00", "pod\xfe\xfe\xfe", "…", "a…b", "a\nb", "a\u202eb", "\x1b[31m", "x\u200dy",
		"\u2028", "\U000e0041",
	} {
		f.Add(seed, seed, seed, seed)
	}
	f.Fuzz(func(t *testing.T, name, display, key, value string) {
		frame, err := seriesWith(func(s *signals.SeriesSpec) {
			s.Signal, s.Display = name, display
			s.Labels = []signals.Label{{Key: key, Value: value}}
			s.Source = signals.Source{PluginID: name, ConnectionID: display}
		})
		if err != nil {
			var refusal *signals.Error
			require.ErrorAs(t, err, &refusal, "a refusal is an *Error")
			require.NotContains(t, refusal.Error(), "\xff", "and holds no text of the input")
			return
		}
		require.NoError(t, frame.Validate(nil))
		value1 := frame.Fields[1]
		texts := []string{
			value1.Name, value1.Display, value1.Labels[0].Key, value1.Labels[0].Value, frame.Meta.Source.PluginID,
			frame.Meta.Source.ConnectionID,
		}
		unsafe := func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
		}
		for _, text := range texts {
			require.True(t, utf8.ValidString(text), "every text of the frame is UTF-8")
			require.Negative(t, strings.IndexFunc(text, unsafe), "and holds no control or format character")
		}
		repaired := false
		for _, text := range []string{name, display, key, value} {
			repaired = repaired || !utf8.ValidString(text) || strings.IndexFunc(text, unsafe) >= 0
		}
		hasCause := false
		for _, cause := range frame.Meta.Truncated.Causes {
			hasCause = hasCause || cause == signals.CauseUTF8
		}
		require.Equal(t, repaired, hasCause, "the cause says that bytes were replaced exactly when some were")

		again, err := seriesWith(func(s *signals.SeriesSpec) {
			s.Signal, s.Display = value1.Name, value1.Display
			s.Labels = value1.Labels
			s.Source = frame.Meta.Source
		})
		require.NoError(t, err)
		require.Equal(t, frame.Fields[1].Name, again.Fields[1].Name, "a repair of repaired text changes nothing")
		require.Equal(t, frame.Fields[1].Display, again.Fields[1].Display)
		require.NotContains(t, again.Meta.Truncated.Causes, signals.CauseUTF8)
	})
}

// FuzzLogSourceText does the same for what a log source says of itself and for a no-data message.
func FuzzLogSourceText(f *testing.F) {
	for _, seed := range []string{"", "api-1/main", "\xff", "a\xffb", "\xe2\x82", "日本語", "\uFFFD"} {
		f.Add(seed, seed, seed)
	}
	f.Fuzz(func(t *testing.T, id, key, message string) {
		b, _ := logsWithASource(t)
		pod, err := b.AddSubject(testPlugin, resource("api-2"))
		require.NoError(t, err)
		source, err := b.AddSource(id, pod, false, signals.Label{Key: key, Value: id})
		if err == nil {
			b.Line(signals.Line{Source: source, Body: []byte(message)})
		} else {
			requireRule(t, err, signals.RuleSourceEntry)
		}
		frame, err := b.Frame()
		require.NoError(t, err)
		require.NoError(t, frame.Validate(nil))
		for _, entry := range frame.Meta.Sources {
			require.True(t, utf8.ValidString(entry.ID))
		}

		noData := signals.NoData(signals.KindEvents, signals.StatusFailed, message)
		require.NoError(t, noData.Validate(nil))
		require.True(t, utf8.ValidString(noData.Meta.Message))
		require.LessOrEqual(t, len(noData.Meta.Message), signals.MaxMessageBytes)
	})
}
