package logs

import (
	"errors"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The refusals of a frame that is made of a batch. Each is a sentence of this package: none holds a byte of what a
// source
// wrote, so any may go into a log.
var (
	// ErrUnknownSource is a line that names a source that no introduction and no earlier frame gave a number.
	ErrUnknownSource = errors.New("logs: a line names a source that the session has no entry for")
	// ErrUnknownSubject is an introduction that names a subject that the session does not hold and that it does not give.
	ErrUnknownSubject = errors.New("logs: an introduction names a subject that the session has no entry for")
	// ErrIntroducedTwice is an introduction of a source that the session already holds.
	ErrIntroducedTwice = errors.New("logs: a source is introduced that the session already holds")
)

// ValidateIntroduction checks an introduction against the caps of the tables, as the builder that makes the frame
// would:
// the id and the labels of the source, and the subject when it is new. The error is the *signals.Error of the rule that
// the introduction breaks. A caller that meets one drops that source alone, and keeps the session and the lines of
// every other source.
func ValidateIntroduction(in *Introduction) error {
	if err := signals.ValidateSource(signals.SourceEntry{ID: in.ID, Labels: in.Labels}); err != nil {
		return err
	}
	if s := in.NewSubject; s != nil {
		if _, err := signals.NewLogs(signals.LogsSpec{}).AddSubject(s.PluginID, s.Subject); err != nil {
			return err
		}
	}
	return nil
}

// numbered is what a frame added to the numbering, which a frame that is not made takes back.
type numbered struct {
	sources  []SourceRef
	subjects []SubjectRef
}

// introduce adds the entries of an introduction to the frame that is being made, and numbers them.
func introduce(builder *signals.LogsBuilder, num *Numbering, in *Introduction, added *numbered) error {
	if _, held := num.sources[in.Source]; held {
		return ErrIntroducedTwice
	}
	subject, held := num.subjects[in.Subject]
	if !held {
		if in.NewSubject == nil {
			return ErrUnknownSubject
		}
		n, err := builder.AddSubject(in.NewSubject.PluginID, in.NewSubject.Subject)
		if err != nil {
			return err
		}
		num.subjects[in.Subject] = n
		added.subjects = append(added.subjects, in.Subject)
		subject = n
	}
	n, err := builder.AddSource(in.ID, subject, in.TimesAreSource, in.Labels...)
	if err != nil {
		return err
	}
	num.sources[in.Source] = n
	added.sources = append(added.sources, in.Source)
	return nil
}

// Frame makes the stream frame of the batch. next is the numbers that the frame must carry, from the session's sink
// (signals.Sink.Next): the sequence number, and the numbers that its first new subject and its first new source get.
// num is the session's numbering, and the frame follows it: a source or a subject that it holds is named by its number
// and is not introduced again, and a new one is numbered and added to the frame's tables, in the frame of its first
// line.
//
// The frame is made once, in one copy of each body into its blob. A frame that is not made, for an entry that the
// builder refuses or a line of a source that has no number, leaves num as it was, so that nothing is numbered that was
// not sent. A batch that holds a body that the body rule changed says so: the frame has CauseUTF8.
func (b Batch) Frame(next signals.Stream, num *Numbering) (signals.Frame, error) {
	if num.sources == nil {
		num.sources, num.subjects = make(map[SourceRef]uint32), make(map[SubjectRef]uint32)
	}
	var added numbered
	rollback := func() { num.Retire(added.sources, added.subjects) }
	builder := signals.NewLogs(signals.LogsSpec{
		Source: b.Source, Stream: &next, Rows: len(b.Lines), Bytes: b.bodyBytes,
	})
	for i := range b.Introductions {
		if err := introduce(builder, num, &b.Introductions[i], &added); err != nil {
			rollback()
			return signals.Frame{}, err
		}
	}
	for i := range b.Lines {
		l := &b.Lines[i]
		n, held := num.sources[l.Source]
		if !held {
			rollback()
			return signals.Frame{}, ErrUnknownSource
		}
		builder.Line(signals.Line{
			Source: n, Time: l.Time, Body: l.body, Severity: l.Severity, Origin: l.Origin, Replay: l.Replay,
		})
	}
	frame, err := builder.Frame()
	if err != nil {
		rollback()
		return signals.Frame{}, err
	}
	if b.Repaired || b.Cut {
		causes := slices.Clone(frame.Meta.Truncated.Causes)
		if b.Repaired {
			causes = append(causes, signals.CauseUTF8)
		}
		if b.Cut {
			causes = append(causes, signals.CauseBytes)
		}
		frame.Meta.Truncated = signals.Cut(causes...)
	}
	return frame, nil
}
