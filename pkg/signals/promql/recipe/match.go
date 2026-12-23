package recipe

import (
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql"
)

// ReservedInput reports whether a text may not be the value of an input: it begins "subject.", and a filled recipe
// holds no more than the text, which would be read as a word of the recipe's about the subject. Whoever takes a value
// from a person refuses it.
func ReservedInput(value string) bool { return strings.HasPrefix(value, subjectPrefix) }

// Match returns the index in Subjects of the subject that a series with these labels, sorted by key, is of. It is the
// Match of a promql.Request. A label that the series has not is the empty text, as the server reads it, so an input
// that has no value matches only a series without the label.
func (c *Compiled) Match(labels []signals.Label) (int, bool) {
	var buf [256]byte
	key := buf[:0]
	for _, name := range c.labels {
		value := ""
		if i, found := slices.BinarySearchFunc(labels, name, func(l signals.Label, name string) int {
			return strings.Compare(l.Key, name)
		}); found {
			value = labels[i].Value
		}
		key = appendKey(key, value)
	}
	at, ok := c.index[string(key)]
	return at, ok
}

// Decode reads the body that answers Query into frames of the recipe's signal in the recipe's unit, with the source of
// the evaluator that was asked, and adds the answer of the subjects that were refused. A current read is answered by a
// row for each of them in a numeric frame of its own, and a range by a frame of each status. With no Query there is no
// body, and nothing of the one given is read.
func (c *Compiled) Decode(body []byte, source signals.Source, window signals.ReadWindow) ([]signals.Frame, error) {
	var frames []signals.Frame
	if len(c.Subjects) > 0 {
		decoded, err := promql.Decode(body, promql.Request{
			Source: source, Signal: c.signal, Unit: c.unit, IdentityScope: signals.ScopeName, Window: window,
			Subjects: c.Subjects, Match: c.Match,
		})
		if err != nil {
			return nil, err
		}
		frames = decoded
	}
	if len(c.Refused) == 0 {
		return frames, nil
	}
	if window.Current == nil {
		return append(frames, c.refusedSpans()...), nil
	}
	b := signals.NewNumeric(signals.NumericSpec{
		Source: source, Rows: len(c.Refused), Signal: c.signal, Unit: c.unit, IdentityScope: signals.ScopeName,
	})
	for _, refusal := range c.Refused {
		n, err := b.AddSubject(refusal.Subject.PluginID, refusal.Subject.Subject)
		if err != nil {
			return nil, err
		}
		b.NoValue(n, refusal.Status, 0)
	}
	frame, err := b.Frame()
	if err != nil {
		return nil, err
	}
	return append(frames, frame), nil
}

// refusedSpans are the frames that answer a range for the refused subjects: one of each status.
func (c *Compiled) refusedSpans() []signals.Frame {
	var statuses []signals.Status
	var out []signals.Frame
	for _, refusal := range c.Refused {
		if !slices.Contains(statuses, refusal.Status) {
			statuses = append(statuses, refusal.Status)
			out = append(out, signals.NoData(signals.KindSeries, refusal.Status, ""))
		}
	}
	return out
}
