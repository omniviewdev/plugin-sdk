package logs

import (
	"errors"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The bounds of a resume. They are logs v2's, and a bound of the state that a resume holds is this package's own.
const (
	// ResumeMaxLines bounds a resume: the lines that a resumed source is asked for, and the lines that are dropped to
	// find the point where it stopped. It is logs v2's ResumeMaxLines.
	ResumeMaxLines = 1000
	// ResumeMaxBytes is the bytes that are dropped to find the point where a source stopped. It is logs v2's
	// ResumeMaxBytes.
	ResumeMaxBytes = 1 << 20
	// MaxResumePoints bounds the points that a session starts with: one for each source that it may hold.
	MaxResumePoints = MaxSources
)

// ResumePoint is where a source of an earlier session stopped, which the host gives back when it opens a session that
// goes on where that one ended: the id of the source, the time of its last line in microseconds, and how many of the
// lines at that time were delivered. It comes from the host, which a plugin does not trust, so ValidateResume checks it
// before a point is used, and a point is used only to ask a source for at most ResumeMaxLines lines from a time.
type ResumePoint struct {
	// ID is the id of the source, which is not empty and at most signals.MaxSourceIDBytes of UTF-8 without a control
	// character.
	ID string
	// After is the time of the last line that was delivered, in epoch microseconds, from 1 to signals.MaxSafeInt.
	After int64
	// SkipAt is how many lines at After were delivered already, from 1 to ResumeMaxLines.
	SkipAt int
}

// The refusals of a resume, in words of this package: none holds a byte that the host sent.
var (
	// ErrResumeTooMany is a resume that has more points than a session has sources.
	ErrResumeTooMany = errors.New("logs: a resume names more sources than a session holds")
	// ErrResumeID is a point whose source id is empty, too long, not UTF-8 or has a control character.
	ErrResumeID = errors.New("logs: a resume point has an id that is not one")
	// ErrResumeTime is a point whose time is not in the range of a frame's times.
	ErrResumeTime = errors.New("logs: a resume point has a time that is not in range")
	// ErrResumeSkip is a point whose count of lines at its time is not in range.
	ErrResumeSkip = errors.New("logs: a resume point has a count of lines that is not in range")
	// ErrResumeTwice is a resume that names a source twice.
	ErrResumeTwice = errors.New("logs: a resume names a source twice")
	// ErrResumeBeforeStart is a point that is earlier than the time that the session reads from: the lines before it
	// are not the session's to read.
	ErrResumeBeforeStart = errors.New("logs: a resume point is earlier than the time that the session reads from")
)

// ValidateResume checks the points of a resume, which the host sent, and returns the first refusal. It reads each point
// once, allocates one set of the ids that it has seen, and its refusals hold none of the ids.
func ValidateResume(points []ResumePoint) error {
	if len(points) > MaxResumePoints {
		return ErrResumeTooMany
	}
	var seen map[string]struct{}
	if len(points) > 1 {
		seen = make(map[string]struct{}, len(points))
	}
	for i := range points {
		p := &points[i]
		switch {
		case !validSourceID(p.ID):
			return ErrResumeID
		case p.After < 1 || p.After > signals.MaxSafeInt:
			return ErrResumeTime
		case p.SkipAt < 1 || p.SkipAt > ResumeMaxLines:
			return ErrResumeSkip
		}
		if seen != nil {
			if _, twice := seen[p.ID]; twice {
				return ErrResumeTwice
			}
			seen[p.ID] = struct{}{}
		}
	}
	return nil
}

// validSourceID reports whether id is an id of a source: not empty, at most signals.MaxSourceIDBytes of UTF-8, and
// without a control character, a format character or a line separator, which the text of an id is never shown with.
func validSourceID(id string) bool {
	if id == "" || len(id) > signals.MaxSourceIDBytes || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// skipper drops the lines of a resumed stream that came before the resume point: the lines before after, and the first
// skipAt lines at after, the ones that were delivered already. It gives up when that takes more than ResumeMaxLines
// lines or ResumeMaxBytes bytes, or when a line has no timestamp to compare. It is logs v2's skipper.
type skipper struct {
	after   int64
	skipAt  int
	skipped int
	lines   int
	bytes   int
	done    bool
}

// filter decides what to do with the next line of the stream: keep it, drop it, or cut the resume. A line that is kept
// after fewer lines at the resume point than were delivered there means that the stream started after the point,
// because a tail of the plugin's source cut it: the lines in between are lost, and the line is kept with gap set.
func (k *skipper) filter(ts int64, size int) (bool, bool, bool) {
	if k.done {
		return true, false, false
	}
	if ts == 0 {
		return false, false, true
	}
	if ts > k.after || ts == k.after && k.skipped >= k.skipAt {
		k.done = true
		return true, k.skipped < k.skipAt, false
	}
	if k.lines >= ResumeMaxLines || k.bytes+size > ResumeMaxBytes {
		return false, false, true
	}
	k.lines++
	k.bytes += size
	if ts == k.after {
		k.skipped++
	}
	return false, false, false
}
