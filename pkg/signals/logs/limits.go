package logs

import "github.com/omniviewdev/plugin-sdk/pkg/signals"

// The bounds of the reader and the batcher. The values are logs v2's, and each says the constant that it equals. The
// bounds of a frame, and of the response that carries it, are the constants of pkg/signals: this package keeps to them
// and holds no figure of its own that they do not name.
const (
	// MaxLineBytes is the longest line that the reader holds as one line. A longer line is read as several, each at
	// most this long, and a line is never held whole before it is cut: what the reader holds of a line is at most
	// MaxLineBytes and one read buffer. It is logs v2's MaxLineBytes and the frame's MaxLogBodyBytes.
	MaxLineBytes = signals.MaxLogBodyBytes

	// LineOverhead is what a line costs against the flow budget of its session beyond its bytes. It is logs v2's
	// lineOverhead.
	LineOverhead = 64

	// scanBufferSize is the buffer that a stream is read through. It is logs v2's scanBufferSize.
	scanBufferSize = 64 << 10

	// maxChunkRows and maxChunkBytes bound what a reader hands over at once. They are logs v2's maxChunkLines and
	// maxChunkBytes.
	maxChunkRows  = signals.MaxBatchRows
	maxChunkBytes = 256 << 10

	// maxBatchFrameBytes bounds the bytes that one batch puts in its frame, the bodies and the entries of the tables
	// that the frame introduces together. A frame holds at most MaxResponseBytes, and what is under it is room for the
	// columns, which hold at most a hundred rows. A batch goes before a line that would take it past this bound.
	maxBatchFrameBytes = signals.MaxResponseBytes - 1<<20

	// maxSkippedLineBytes is the most that the reader skips of one line that it drops: a line that is dropped is read
	// to its end, which is the bound of a resume (a line that is longer than a line may be does not let a resume find
	// its point), and a stream of one line that never ends is not read for ever.
	maxSkippedLineBytes = MaxLineBytes

	// maxSGRBytes is the longest escape sequence that a body keeps, the introducer and the final byte included.
	maxSGRBytes = signals.MaxLogSGRBytes
)

// LineCredit is what a line of n bytes costs against the flow budget of its session. It is logs v2's lineCredit.
func LineCredit(n int) int64 { return int64(n) + LineOverhead }

// sizes are the bounds that a reader keeps to. A test makes them small to reach them with a few bytes, and everything
// else uses the constants above.
type sizes struct {
	// buffer is the buffer that a stream is read through.
	buffer int
	// line is the longest line that is held as one.
	line int
	// body is the longest body of a row.
	body int
	// chunkRows and chunkBytes bound a chunk.
	chunkRows, chunkBytes int
	// skip is the most that is read of a line that is dropped.
	skip int
}

func defaultSizes() sizes {
	return sizes{
		buffer: scanBufferSize, line: MaxLineBytes, body: signals.MaxLogBodyBytes, chunkRows: maxChunkRows,
		chunkBytes: maxChunkBytes, skip: maxSkippedLineBytes,
	}
}
