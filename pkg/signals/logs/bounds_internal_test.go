package logs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// What the reader holds of a line that the rule makes longer is held to the bound of a chunk: a repaired line is
// repaired a chunk at a time, and the slab of a chunk is never grown to the whole of the expanded line.

// slabBound is the most that a chunk's slab may be asked to hold beyond the clean text before a change: the room of a
// chunk, and the colour sequence that a segment ends after.
const slabBound = maxChunkBytes + maxSGRBytes

func TestALineThatTheRuleMakesThreeTimesLongerIsRepairedAChunkAtATime(t *testing.T) {
	c := read(t, strings.Repeat("\x00", MaxLineBytes)+"\n", Options{detect: func([]byte) severity.Severity {
		return severity.Error
	}})
	var total int
	for i, chunk := range c.all() {
		require.LessOrEqual(t, cap(chunk.slab), slabBound, "chunk %d", i)
		var credit int64
		for j := range chunk.Len() {
			body := chunk.Body(j)
			total += len(body)
			require.Equal(t, strings.Repeat(fffd, len(body)/len(fffd)), string(body))
			require.True(t, chunk.Row(j).Repaired)
			credit += LineCredit(len(body))
		}
		require.Equal(t, credit, chunk.Credit(), "the credit of a chunk is what the rows in it cost")
	}
	require.Equal(t, MaxLineBytes*len(fffd), total)

	rows, _ := c.rows()
	require.Greater(t, len(rows), 1, "the line is read as the rows of its segments")
	require.Equal(t, severity.Error, rows[0].Severity)
	for _, row := range rows[1:] {
		require.Zero(t, row.Time)
		require.Empty(t, row.Severity, "a continuation has none")
	}
}

func TestACleanStartOfALineThatIsThenRepairedIsHeldOnceAndTheRestAChunkAtATime(t *testing.T) {
	clean := 900 << 10
	c := read(t, strings.Repeat("a", clean)+strings.Repeat("\x00", MaxLineBytes-clean)+"\n", Options{})
	var total int
	for _, chunk := range c.all() {
		require.LessOrEqual(t, cap(chunk.slab), clean+slabBound)
		for j := range chunk.Len() {
			total += len(chunk.Body(j))
		}
	}
	require.Equal(t, clean+(MaxLineBytes-clean)*len(fffd), total)
}

// A short line that the rule changes costs no more than a short line: it does not close the chunk that it is in.
func TestShortRepairedLinesFillChunksLikeAnyLines(t *testing.T) {
	c := read(t, strings.Repeat("a\x00b\n", 250), Options{})
	var counts []int
	for _, chunk := range c.all() {
		counts = append(counts, chunk.Len())
	}
	require.Equal(t, []int{100, 100, 50}, counts)
}

// The replay of a line is read once, for the line, and every piece of the line has it: a long line that the source held
// when the stream opened is not live after its first piece, and only the last row of the last replay line says that
// the replay is over.
func TestTheReplayOfALongLineIsTheReplayOfAllItsPieces(t *testing.T) {
	var calls int
	opts := Options{sizes: defaultSizes(), Replay: func() (bool, bool) {
		calls++
		return calls <= 2, calls == 2
	}}
	opts.sizes.line, opts.sizes.body = 10, 10
	c := read(t, strings.Repeat("a", 25)+"\n"+strings.Repeat("b", 25)+"\nlive\n", opts)
	rows, bodies := c.rows()
	require.Equal(t, []string{
		strings.Repeat("a", 10), strings.Repeat("a", 10), "aaaaa", strings.Repeat("b", 10), strings.Repeat("b", 10), "bbbbb",
		"live",
	}, bodies)
	require.Equal(t, 3, calls, "the replay is asked of a line, and not of a piece")
	var replay, last []bool
	for _, row := range rows {
		replay, last = append(replay, row.Replay), append(last, row.Last)
	}
	require.Equal(t, []bool{true, true, true, true, true, true, false}, replay)
	require.Equal(t, []bool{false, false, false, false, false, true, false}, last)
}

// A line is kept or dropped whole: the filter is asked once of the line, at its head.
func TestALongLineIsKeptOrDroppedWholeByTheFilter(t *testing.T) {
	var sizes []int
	var replays int
	opts := Options{
		sizes: defaultSizes(),
		Filter: func(_ int64, size int) (bool, bool, bool) {
			sizes = append(sizes, size)
			return size != 10, false, false
		},
		Replay: func() (bool, bool) { replays++; return false, false },
	}
	opts.sizes.line, opts.sizes.body = 10, 10
	c := read(t, strings.Repeat("a", 25)+"\nshort\n", opts)
	_, bodies := c.rows()
	require.Equal(t, []string{"short"}, bodies, "the pieces of a dropped line are dropped with it")
	require.Equal(t, []int{10, 5}, sizes)
	require.Equal(t, 1, replays, "a dropped line is not replay")

	opts.Filter = func(int64, int) (bool, bool, bool) { return false, false, true }
	err := ReadSource(t.Context(), io.NopCloser(strings.NewReader(strings.Repeat("a", 25)+"\n")), opts,
		func(_ context.Context, _ *Chunk) error { return nil })
	require.ErrorIs(t, err, ErrResumeCut)
}

// A source may end a stream with a reason, as a value or as a pointer, and a wrapper of either. The last line, which no
// line break ended, is delivered whichever it is.
func TestTheLastLineIsDeliveredWhateverFormTheEndingReasonHas(t *testing.T) {
	value := EndedError{Reason: "the container was deleted"}
	var pointer error = &EndedError{Reason: "the container was deleted"}
	for name, err := range map[string]error{
		"value":           value,
		"pointer":         pointer,
		"wrapped value":   fmt.Errorf("closing: %w", value),
		"wrapped pointer": fmt.Errorf("closing: %w", pointer),
	} {
		var lines []string
		got := scanLines(io.MultiReader(strings.NewReader("a\nlast"), errReader{err}), defaultSizes(), nil,
			func(p piece) bool {
				lines = append(lines, string(bytes.Clone(p.content)))
				return true
			})
		require.ErrorIs(t, got, err, name)
		require.Equal(t, []string{"a", "last"}, lines, name)
	}
}
