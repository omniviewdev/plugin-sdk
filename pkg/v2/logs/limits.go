package logsv2

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Bounds of the text and the lists a plugin describes its sources with. The text of a source
// travels in every message that lists, selects or reports it, and protobuf text is UTF-8: a
// source beyond these bounds is dropped where it enters a session, instead of ending the stream
// that would carry it.
const (
	// MaxSourceIDBytes bounds LogSource.ID, which must not be empty.
	MaxSourceIDBytes = 1024
	// MaxSourceKindBytes bounds LogSource.Kind.
	MaxSourceKindBytes = 64
	// MaxSourceLabelBytes bounds LogSource.Label.
	MaxSourceLabelBytes = 2048
	// MaxSourceLabels bounds the entries of LogSource.Labels.
	MaxSourceLabels = 16
	// MaxSourceLabelKeyBytes bounds a key of LogSource.Labels.
	MaxSourceLabelKeyBytes = 64
	// MaxSourceLabelValueBytes bounds a value of LogSource.Labels.
	MaxSourceLabelValueBytes = 512
	// MaxSourceRank bounds the values of LogSource.Rank.
	MaxSourceRank = 16
	// MaxSourceInstanceBytes bounds LogSource.Instance.
	MaxSourceInstanceBytes = 1024
	// MaxReasonBytes bounds the text a plugin gives for a change of its catalog or for the end of a
	// source: SourceEvent.Reason and EndedError.Reason. Text beyond it is cut where a character ends.
	MaxReasonBytes = 256
)

// Bounds of what a plugin registers. A registration that is beyond them is refused when the
// manager is made.
const (
	// MaxResourceKeyBytes bounds the key of a log resource.
	MaxResourceKeyBytes = 256
	// MaxKindKeyBytes bounds the key of a source kind.
	MaxKindKeyBytes = 64
	// MaxDimensionKeyBytes bounds the key of a dimension, which is a key of LogSource.Labels.
	MaxDimensionKeyBytes = MaxSourceLabelKeyBytes
	// MaxDisplayLabelBytes bounds the label of a dimension and of an option: the text the UI shows.
	MaxDisplayLabelBytes = 256
	// MaxLimitCeiling bounds LogResource.LimitCeiling. The snapshot of a session lists at most its
	// limit plus SnapshotSelectedExtra sources, and the limit is at most the ceiling, so the ceiling
	// bounds the reply that holds a snapshot, which must fit the wire.
	MaxLimitCeiling = 1000
)

// clipBytes is how much of a text of a plugin goes into a log line.
const clipBytes = 64

// textProblem says what is wrong with a text that may hold at most limit bytes of UTF-8, or
// returns "" when it is fine. The length is checked first, so that a text that is far too long is
// not scanned.
func textProblem(what, s string, limit int) string {
	switch {
	case len(s) > limit:
		return fmt.Sprintf("the %s is longer than %d bytes", what, limit)
	case !utf8.ValidString(s):
		return fmt.Sprintf("the %s is not valid UTF-8", what)
	}
	return ""
}

// sourceProblem says what is wrong with the description of a source, or returns "" when the
// source is within the bounds. What it says holds none of the source's text.
func sourceProblem(src *LogSource) string {
	if src.ID == "" {
		return "the ID is empty"
	}
	if p := textProblem("ID", src.ID, MaxSourceIDBytes); p != "" {
		return p
	}
	if p := textProblem("kind", src.Kind, MaxSourceKindBytes); p != "" {
		return p
	}
	if p := textProblem("label", src.Label, MaxSourceLabelBytes); p != "" {
		return p
	}
	if len(src.Labels) > MaxSourceLabels {
		return fmt.Sprintf("there are more than %d labels", MaxSourceLabels)
	}
	for key, value := range src.Labels {
		if p := textProblem("key of a label", key, MaxSourceLabelKeyBytes); p != "" {
			return p
		}
		if p := textProblem("value of a label", value, MaxSourceLabelValueBytes); p != "" {
			return p
		}
	}
	if len(src.Rank) > MaxSourceRank {
		return fmt.Sprintf("the rank has more than %d values", MaxSourceRank)
	}
	return textProblem("instance", src.Instance, MaxSourceInstanceBytes)
}

// cleanReason makes the text a plugin gives for an event of the catalog, or for the end of a
// source, fit a line of the view: bytes that are not UTF-8 become the replacement character,
// and what is beyond MaxReasonBytes is cut where a character ends.
func cleanReason(reason string) string {
	if len(reason) <= MaxReasonBytes && utf8.ValidString(reason) {
		return reason
	}
	reason = strings.ToValidUTF8(reason, "\uFFFD")
	if len(reason) > MaxReasonBytes {
		cut := MaxReasonBytes
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut]
	}
	return reason
}

// clip is text of a plugin as a log line may hold it: quoted, and not longer than a name.
func clip(s string) string {
	if len(s) > clipBytes {
		s = s[:clipBytes]
	}
	return strconv.Quote(s)
}

// registrationText refuses a text of a registration that is not UTF-8 or is longer than limit.
func registrationText(what, s string, limit int) error {
	if len(s) <= limit && utf8.ValidString(s) {
		return nil
	}
	return resourceError("INVALID_REQUEST", fmt.Sprintf("%s must be UTF-8 text of at most %d bytes.", what, limit))
}
