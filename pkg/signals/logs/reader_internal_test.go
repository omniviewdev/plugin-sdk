package logs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// collector is a Deliver that keeps what it was handed.
type collector struct {
	mu     sync.Mutex
	chunks []*Chunk
}

func (c *collector) deliver(_ context.Context, chunk *Chunk) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chunks = append(c.chunks, chunk)
	return nil
}

func (c *collector) all() []*Chunk {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Chunk(nil), c.chunks...)
}

// rows returns every row that was delivered, with its body.
func (c *collector) rows() ([]Row, []string) {
	var rows []Row
	var bodies []string
	for _, chunk := range c.all() {
		for i := range chunk.rows {
			rows = append(rows, chunk.rows[i])
			bodies = append(bodies, chunk.Body(i))
		}
	}
	return rows, bodies
}

func read(t testing.TB, input string, opts Options) *collector {
	t.Helper()
	var c collector
	require.NoError(t, ReadSource(t.Context(), io.NopCloser(strings.NewReader(input)), opts, c.deliver))
	return &c
}

func TestEachSourceLineGetsItsSeverityOnce(t *testing.T) {
	var seen []string
	opts := Options{detect: func(line []byte) severity.Severity {
		seen = append(seen, string(line))
		return severity.Warning
	}}
	long := strings.Repeat("x", 25)
	opts.sizes = defaultSizes()
	opts.sizes.line = 10
	opts.sizes.body = 10
	c := read(t, "one\ntwo\n"+long+"\nthree\n", opts)
	rows, bodies := c.rows()
	require.Equal(t, []string{"one", "two", long[:10], "three"}, seen, "the head of a long line once, no piece after it")
	require.Len(t, rows, 6, "two short lines, the three pieces of a long one, and a short one")
	require.Equal(t, []string{"one", "two", long[:10], long[10:20], long[20:], "three"}, bodies)
	for i, row := range rows {
		want := severity.Warning
		if i == 3 || i == 4 {
			want = ""
		}
		require.Equal(t, want, row.Severity, "row %d", i)
	}
}

func TestSeverityIsReadOfTheLineAfterItsTimestamp(t *testing.T) {
	c := read(t, "2026-01-01T00:00:01Z ERROR: it broke\n{\"level\":\"debug\",\"msg\":\"x\"}\nplain\n", Options{})
	rows, _ := c.rows()
	require.Equal(t, severity.Error, rows[0].Severity)
	require.Equal(t, severity.Debug, rows[1].Severity)
	require.Empty(t, rows[2].Severity, "a line that states none has none, which is a null in the frame")
}

func TestAContinuationPieceHasTimeZeroAndNoSeverity(t *testing.T) {
	opts := Options{sizes: defaultSizes()}
	opts.sizes.line, opts.sizes.body = 40, 40
	line := "2026-01-01T00:00:01Z ERROR " + strings.Repeat("y", 100)
	c := read(t, line+"\n", opts)
	rows, _ := c.rows()
	require.Greater(t, len(rows), 2)
	require.NotZero(t, rows[0].Time)
	require.Equal(t, severity.Error, rows[0].Severity)
	for _, row := range rows[1:] {
		require.Zero(t, row.Time)
		require.Empty(t, row.Severity)
	}
}

func TestALifecycleLineKeepsItsOwnLevel(t *testing.T) {
	// The text reads as an error, and the level that the SDK states is the one that the line has.
	line := Lifecycle(7, severity.Info, "ERROR: restarted: the container exited", 42, true)
	require.Equal(t, severity.Info, line.Severity)
	require.Equal(t, "system", string(line.Origin))
	require.Equal(t, SourceRef(7), line.Source)
	require.Equal(t, int64(42), line.Time)
	require.True(t, line.Replay)
	require.Equal(t, "ERROR: restarted: the container exited", line.Body())
	require.False(t, line.Repaired())

	// The text of a reason is held to the body rule like any other body.
	bad := Lifecycle(1, severity.Warning, "restarted: \x1b]0;x\x07", 0, false)
	require.Equal(t, "restarted: "+fffd+"]0;x"+fffd, bad.Body())
	require.True(t, bad.Repaired())
}

func TestTheBodyBytesAreTheSourcesBytes(t *testing.T) {
	input := "plain\n\ttabbed\n\x1b[31mred\x1b[0m\nhéllo 日本語\n"
	c := read(t, input, Options{})
	rows, bodies := c.rows()
	require.Equal(t, []string{"plain", "\ttabbed", "\x1b[31mred\x1b[0m", "héllo 日本語"}, bodies)
	for _, row := range rows {
		require.False(t, row.Repaired)
	}
	// The body is a part of the one slab of its chunk, and not a copy of its own.
	chunk := c.all()[0]
	require.True(t, bytes.Equal(chunk.slab, []byte("plain\ttabbed\x1b[31mred\x1b[0mhéllo 日本語")))
}

func TestABodyThatTheRuleChangedIsSaidToBeRepaired(t *testing.T) {
	c := read(t, "fine\nbad \xff byte\nctl \x00 char\nzero\u200bwidth\nfine again\n", Options{})
	rows, bodies := c.rows()
	require.Equal(t, []string{
		"fine", "bad " + fffd + " byte", "ctl " + fffd + " char", "zero" + fffd + "width", "fine again",
	}, bodies)
	require.Equal(t, []bool{false, true, true, true, false}, []bool{
		rows[0].Repaired, rows[1].Repaired, rows[2].Repaired, rows[3].Repaired, rows[4].Repaired,
	})
}

// A line that the rule makes longer is cut at the limit of a body, between characters, and the pieces are rows.
func TestABodyThatTheRuleMadeLongerIsCutAtTheLimitOfABody(t *testing.T) {
	opts := Options{sizes: defaultSizes()}
	opts.sizes.line, opts.sizes.body = 20, 20
	c := read(t, strings.Repeat("\xff", 20)+"\n", opts)
	rows, bodies := c.rows()
	require.Greater(t, len(rows), 1)
	var joined strings.Builder
	for i, body := range bodies {
		require.LessOrEqual(t, len(body), 20)
		require.True(t, strings.HasSuffix(body, fffd) && !strings.Contains(body, "\xff"))
		require.True(t, rows[i].Repaired)
		joined.WriteString(body)
	}
	require.Equal(t, strings.Repeat(fffd, 20), joined.String())
}

// A row that a body is cut into keeps every colour that it holds whole: the cut goes before a sequence that it would
// fall inside.
func TestABodyIsNotCutInsideAColour(t *testing.T) {
	opts := Options{sizes: defaultSizes()}
	opts.sizes.line, opts.sizes.body = 40, 40
	colour := "\x1b[1;31m"
	for before := 30; before <= 40; before++ {
		c := read(t, strings.Repeat("a", before)+colour+"tail"+strings.Repeat("b", 50)+"\n", opts)
		_, bodies := c.rows()
		require.Greater(t, len(bodies), 1)
		var joined strings.Builder
		for _, body := range bodies {
			requireCleanBody(t, []byte(body))
			joined.WriteString(body)
		}
		require.Equal(t, strings.Repeat("a", before)+colour+"tail"+strings.Repeat("b", 50), joined.String(), "%d", before)
	}
}

// A time that no frame can hold is not a time. The line keeps its words, and the row has no time.
func TestATimestampBeyondWhatAFrameHoldsIsTextOfTheLine(t *testing.T) {
	for _, line := range []string{"0000-01-01T00:00:00Z hello", "9999-12-31T23:59:59.999999Z hello"} {
		rows, bodies := read(t, line+"\n", Options{}).rows()
		require.Len(t, rows, 1)
		require.Zero(t, rows[0].Time)
		require.Equal(t, line, bodies[0])
	}
}

func TestAChunkIsHandedOverAtTheLimitsOfALineCountAndOfBytes(t *testing.T) {
	opts := Options{sizes: defaultSizes()}
	opts.sizes.chunkRows, opts.sizes.chunkBytes = 100, 100
	c := read(t, strings.Repeat("0123456789\n", 250), opts)
	var counts []int
	for _, chunk := range c.all() {
		counts = append(counts, chunk.Len())
		require.LessOrEqual(t, chunk.Len(), 100)
	}
	// Ten bytes of body a line: the byte limit of a hundred is reached by the tenth line.
	require.Equal(t, slices.Repeat([]int{10}, 25), counts)

	opts.sizes.chunkBytes = 1 << 20
	c = read(t, strings.Repeat("0123456789\n", 250), opts)
	counts = nil
	for _, chunk := range c.all() {
		counts = append(counts, chunk.Len())
	}
	require.Equal(t, []int{100, 100, 50}, counts)
}

func TestTheCreditOfAChunkIsWhatItsLinesCost(t *testing.T) {
	c := read(t, "abc\ndefgh\n", Options{})
	require.Equal(t, LineCredit(3)+LineCredit(5), c.all()[0].Credit())
	require.Equal(t, 64, LineOverhead)
}

func TestTheReplayAndTheFilterAreAppliedToEachLine(t *testing.T) {
	var taken int
	opts := Options{
		Replay: func() (bool, bool) {
			taken++
			return taken <= 2, taken == 2
		},
		Filter: func(_ int64, size int) (bool, bool, bool) { return size != 3, size == 4, false },
	}
	c := read(t, "abc\nabcd\nabcde\nabcdef\n", opts)
	rows, bodies := c.rows()
	require.Equal(t, []string{"abcd", "abcde", "abcdef"}, bodies, "a line that the filter drops is not a row")
	require.Equal(t, []bool{true, true, false}, []bool{rows[0].Replay, rows[1].Replay, rows[2].Replay})
	require.Equal(t, []bool{false, true, false}, []bool{rows[0].Last, rows[1].Last, rows[2].Last})
	require.Equal(t, []bool{true, false, false}, []bool{rows[0].Gap, rows[1].Gap, rows[2].Gap})
	require.Equal(t, 3, taken, "a line that the filter drops is not counted as replay")
}

func TestAFilterThatCutsEndsTheReadWithTheResumeError(t *testing.T) {
	var c collector
	opts := Options{Filter: func(int64, int) (bool, bool, bool) { return false, false, true }}
	err := ReadSource(t.Context(), io.NopCloser(strings.NewReader("a\nb\n")), opts, c.deliver)
	require.ErrorIs(t, err, ErrResumeCut)
	require.Empty(t, c.all())
}

func TestTheReasonThatEndsAStreamIsReturnedAfterItsLastLine(t *testing.T) {
	ended := EndedError{Reason: "gone"}
	var c collector
	rc := io.NopCloser(io.MultiReader(strings.NewReader("a\nlast"), errReader{ended}))
	err := ReadSource(t.Context(), rc, Options{}, c.deliver)
	require.ErrorIs(t, err, ended)
	_, bodies := c.rows()
	require.Equal(t, []string{"a", "last"}, bodies)
}

// pipe is a stream that a test writes to by hand.
type pipe struct {
	*io.PipeReader
	closed atomic.Int32
}

func (p *pipe) Close() error {
	p.closed.Add(1)
	return p.PipeReader.Close()
}

func TestAQuietStreamIsFlushedBeforeTheNextBlockingRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		var c collector
		done := make(chan error, 1)
		go func() { done <- ReadSource(t.Context(), &pipe{PipeReader: pr}, Options{}, c.deliver) }()
		_, err := pw.Write([]byte("a\nb\n"))
		require.NoError(t, err)
		synctest.Wait()
		require.Len(t, c.all(), 1, "the lines were handed over while the reader waits for more, and not after a delay")
		_, bodies := c.rows()
		require.Equal(t, []string{"a", "b"}, bodies)
		_, err = pw.Write([]byte("c\n"))
		require.NoError(t, err)
		synctest.Wait()
		require.Len(t, c.all(), 2)
		require.NoError(t, pw.Close())
		require.NoError(t, <-done)
		require.Len(t, c.all(), 2, "a stream that ends has nothing more to hand over")
	})
}

func TestNoGoroutineOutlivesAStreamThatIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		stream := &pipe{PipeReader: pr}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		var c collector
		go func() { done <- ReadSource(ctx, stream, Options{}, c.deliver) }()
		_, err := pw.Write([]byte("a\n"))
		require.NoError(t, err)
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		require.EqualValues(t, 1, stream.closed.Load(), "the stream is closed once, so that a blocked read ends")
		// The bubble ends only when every goroutine in it has returned: one that outlived the stream would be a deadlock.
	})
}

func TestNoGoroutineOutlivesAStreamThatEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		stream := &pipe{PipeReader: pr}
		done := make(chan error, 1)
		var c collector
		go func() { done <- ReadSource(t.Context(), stream, Options{}, c.deliver) }()
		_, err := pw.Write([]byte("a\n"))
		require.NoError(t, err)
		require.NoError(t, pw.Close())
		require.NoError(t, <-done)
		require.EqualValues(t, 1, stream.closed.Load())
	})
}

func TestAReceiverThatWaitsForCreditIsEndedByTheCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		ctx, cancel := context.WithCancel(t.Context())
		deliver := func(ctx context.Context, _ *Chunk) error {
			<-ctx.Done()
			return context.Cause(ctx)
		}
		done := make(chan error, 1)
		go func() { done <- ReadSource(ctx, &pipe{PipeReader: pr}, Options{}, deliver) }()
		go func() { _, _ = pw.Write([]byte("a\nb\n")) }()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

func TestAReceiverThatRefusesEndsTheReadEvenWhileItWaitsForBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pr, pw := io.Pipe()
		refused := errors.New("refused")
		done := make(chan error, 1)
		go func() {
			done <- ReadSource(t.Context(), &pipe{PipeReader: pr}, Options{}, func(context.Context, *Chunk) error {
				return refused
			})
		}()
		_, err := pw.Write([]byte("a\n"))
		require.NoError(t, err)
		synctest.Wait()
		require.ErrorIs(t, <-done, refused, "the stream was closed, and the read that was blocked ended")
	})
}

type panickyCloser struct{ io.Reader }

func (panickyCloser) Close() error { panic("close") }

func TestACloseThatPanicsDoesNotCrashTheReader(t *testing.T) {
	var c collector
	require.NotPanics(t, func() {
		err := ReadSource(t.Context(), panickyCloser{strings.NewReader("a\n")}, Options{}, c.deliver)
		require.NoError(t, err)
	})
	synctest.Test(t, func(t *testing.T) {
		pr, _ := io.Pipe()
		ctx, cancel := context.WithCancel(t.Context())
		stream := struct {
			io.Reader
			io.Closer
		}{pr, closerFunc(func() error { defer func() { _ = pr.Close() }(); panic("close") })}
		done := make(chan error, 1)
		go func() { done <- ReadSource(ctx, stream, Options{}, c.deliver) }()
		synctest.Wait()
		cancel()
		require.Error(t, <-done)
	})
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// A chunk costs a constant number of allocations whatever its lines: its rows and its slab, sized by the chunk before
// it.
func TestAChunkAllocatesAConstantNumberOfTimes(t *testing.T) {
	stream := func(lines int) []byte { return bytes.Repeat([]byte("GET /api/v1/orders/000001 200 served\n"), lines) }
	run := func(data []byte) float64 {
		return testing.AllocsPerRun(5, func() {
			err := ReadSource(context.Background(), io.NopCloser(bytes.NewReader(data)), Options{},
				func(context.Context, *Chunk) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	small, large := run(stream(1_000)), run(stream(10_000))
	perChunk := func(allocs float64, lines int) float64 { return allocs / float64(lines/maxChunkRows) }
	require.LessOrEqual(t, perChunk(large, 10_000), 4.0, "allocations for each chunk of a hundred lines")
	require.LessOrEqual(t, large, small*11, "ten times the lines is ten times the chunks and no more")
}

// What a reader makes of any bytes is bodies that hold what the rule allows, in chunks within their bounds.
func FuzzReadSource(f *testing.F) {
	for _, seed := range []string{
		"", "a\n", "2026-01-01T00:00:01Z ERROR x\n", "\x1b[31mred\x1b[0m\n\x1b]0;t\x07\n", "\xff\xfe\n\x00\n",
		"zero\u200bwidth\n", strings.Repeat("é", 50) + "\n", strings.Repeat("\xff", 60),
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		opts := Options{sizes: defaultSizes()}
		// A body is at least as long as a colour sequence, which a cut keeps whole.
		opts.sizes.buffer, opts.sizes.line, opts.sizes.body, opts.sizes.chunkRows, opts.sizes.chunkBytes = 16, 40, 40, 5, 64
		var c collector
		require.NoError(t, ReadSource(t.Context(), io.NopCloser(bytes.NewReader(in)), opts, c.deliver))
		for _, chunk := range c.all() {
			// A chunk goes at its row bound, and a line that the rule makes longer adds the rows that it is cut into.
			require.LessOrEqual(t, chunk.Len(), opts.sizes.chunkRows+4*opts.sizes.line/opts.sizes.body*3)
			var credit int64
			for i := range chunk.Len() {
				body := chunk.Body(i)
				require.LessOrEqual(t, len(body), opts.sizes.body)
				requireCleanBody(t, body)
				credit += LineCredit(len(body))
			}
			// The rows are charged, and so is the room that a line that the rule changed reserved and did not use,
			// which is at most what three times the input comes to.
			require.GreaterOrEqual(t, chunk.Credit(), credit)
			require.LessOrEqual(t, chunk.Credit(), credit+expansion*int64(len(in)))
		}
	})
}
