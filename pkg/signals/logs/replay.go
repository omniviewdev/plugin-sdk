package logs

// replayCount follows one opening's stream against the number of lines that the plugin counted as replay: the lines
// that the source already held when the stream opened, which come first. A nil *replayCount is a stream that takes no
// part in replay markers. It is logs v2's replayCount.
type replayCount struct {
	finite    bool  // the stream ends: every line is replay and its end is the boundary
	remaining int64 // lines of the counted replay still to come
}

// empty reports whether the stream has no replay to deliver, so it is caught up as soon as it opens.
func (c *replayCount) empty() bool { return c != nil && !c.finite && c.remaining == 0 }

// take records one line read from the stream. It reports whether the line is replay and whether it is the last of the
// counted replay. A line of a continuation piece is not asked: a line is asked once (Options.Replay).
func (c *replayCount) take() (bool, bool) {
	switch {
	case c == nil:
		return false, false
	case c.finite:
		return true, false
	case c.remaining <= 0:
		return false, false
	}
	c.remaining--
	return true, c.remaining == 0
}
