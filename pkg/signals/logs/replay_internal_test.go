package logs

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestANilReplayCountTakesNoPartInMarkers(t *testing.T) {
	var c *replayCount
	require.False(t, c.empty())
	replay, last := c.take()
	require.False(t, replay)
	require.False(t, last)
}

func TestACountedReplayEndsAtItsLastLine(t *testing.T) {
	c := &replayCount{remaining: 3}
	require.False(t, c.empty())
	var replays, lasts []bool
	for range 5 {
		replay, last := c.take()
		replays, lasts = append(replays, replay), append(lasts, last)
	}
	require.Equal(t, []bool{true, true, true, false, false}, replays)
	require.Equal(t, []bool{false, false, true, false, false}, lasts)
}

func TestAStreamWithNothingToReplayIsCaughtUpWhenItOpens(t *testing.T) {
	require.True(t, (&replayCount{remaining: 0}).empty())
	require.False(t, (&replayCount{finite: true}).empty(), "a stream that ends is all replay")
}

func TestAFiniteStreamIsAllReplayAndHasNoLastLine(t *testing.T) {
	c := &replayCount{finite: true}
	for range 4 {
		replay, last := c.take()
		require.True(t, replay)
		require.False(t, last, "the end of the stream is its boundary")
	}
}
