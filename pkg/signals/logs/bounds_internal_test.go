package logs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"reflect"
	"slices"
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
			require.Equal(t, strings.Repeat(fffd, len(body)/len(fffd)), body)
			require.True(t, chunk.Row(j).Repaired)
			credit += LineCredit(len(body))
		}
		require.GreaterOrEqual(t, chunk.Credit(), credit, "the credit of a chunk is at least what the rows in it cost")
		require.LessOrEqual(t, chunk.Credit(), credit+maxSGRBytes, "and what its room did not use, which is a colour")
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
	require.Equal(t, []int{10, 10, 5, 5}, sizes, "the pieces of a dropped line are asked of the filter, which counts them")
	require.Equal(t, 1, replays, "a dropped line is not replay")

	opts.Filter = func(int64, int) (bool, bool, bool) { return false, false, true }
	err := ReadSource(t.Context(), io.NopCloser(strings.NewReader(strings.Repeat("a", 25)+"\n")), opts,
		func(_ context.Context, _ *Chunk) error { return nil })
	require.ErrorIs(t, err, ErrResumeCut)
}

// A line that is dropped is skipped to its end, and what that takes is bounded, whatever the filter says: a resume that
// cannot find its point within the bound of a line is cut, and a stream of one endless line ends there and not never.
func TestAnEndlessDroppedLineEndsAtTheBound(t *testing.T) {
	src := &endless{}
	opts := Options{Filter: func(int64, int) (bool, bool, bool) { return false, false, false }}
	err := ReadSource(t.Context(), io.NopCloser(src), opts, func(context.Context, *Chunk) error { return nil })
	require.ErrorIs(t, err, ErrResumeCut)
	require.LessOrEqual(t, src.served, 2*MaxLineBytes+2*scanBufferSize+2*maxSGRBytes,
		"what was read of a line that is dropped is its bound and what the buffer holds ahead of it")
}

func TestTheFilterThatCutsOnAContinuationOfADroppedLineCutsTheRead(t *testing.T) {
	var calls int
	opts := Options{sizes: defaultSizes(), Filter: func(ts int64, _ int) (bool, bool, bool) {
		calls++
		return false, false, ts == 0 // a piece that has no time to compare, as a skipper reads it
	}}
	opts.sizes.line, opts.sizes.body = 40, 40
	err := ReadSource(t.Context(), io.NopCloser(strings.NewReader("2026-01-01T00:00:00Z "+strings.Repeat("a", 60)+"\n")),
		opts, func(context.Context, *Chunk) error { return nil })
	require.ErrorIs(t, err, ErrResumeCut)
	require.Equal(t, 2, calls, "the head is dropped, and its first continuation is where the filter cuts")
}

// A body can be read, and not written to: what a frame is made of is not a slice that the caller holds.
func TestWhatABodyGivesBackCannotBeWrittenThrough(t *testing.T) {
	line := NewLine(1, 1, []byte("abc"), "", "", false)
	method, ok := reflect.TypeOf(line).MethodByName("Body")
	require.True(t, ok)
	require.Equal(t, reflect.String, method.Type.Out(0).Kind())
	method, ok = reflect.TypeOf(&Chunk{}).MethodByName("Body")
	require.True(t, ok)
	require.Equal(t, reflect.String, method.Type.Out(0).Kind())
}

// What a flushed chunk holds is what its lines need: a line that the rule changes reserves three times its bytes at
// most, and a hundred of them that are each handed over alone are a hundred small slabs and not a hundred chunks.
func TestAChunkOfARepairedLineReservesWhatTheLineNeedsAndChargesWhatItReserved(t *testing.T) {
	pieces := slices.Repeat([]string{"\x00\n"}, 100)
	var c collector
	require.NoError(t, ReadSource(t.Context(), io.NopCloser(&chunked{pieces: pieces}), Options{}, c.deliver))
	chunks := c.all()
	require.Len(t, chunks, 100, "each line is handed over before the next read")
	for i, chunk := range chunks {
		require.LessOrEqual(t, cap(chunk.slab), minHintBytes, "chunk %d", i)
		require.Equal(t, LineCredit(len(fffd)), chunk.Credit())
	}

	// A line that keeps most of what it reserves is charged the reservation: three bytes of room for each byte that is
	// left to read, and the room that a colour sequence did not use is paid for.
	c = collector{}
	line := "\x00\x1b[31m\n"
	require.NoError(t, ReadSource(t.Context(), io.NopCloser(&chunked{pieces: []string{line}}), Options{}, c.deliver))
	chunk := c.all()[0]
	reserved := 3 * len(strings.TrimSuffix(line, "\n"))
	require.Equal(t, LineCredit(len(fffd)+len("\x1b[31m"))+int64(reserved-len(fffd)-len("\x1b[31m")), chunk.Credit())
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
