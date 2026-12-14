package logsv2

import (
	"bytes"
	"fmt"
)

// The lines the benchmarks of the reader and of the wire are run on, one shape for each kind of line the comparison
// suite names: what a plain line costs, what a structured one costs, what a line of the characters that JSON
// escapes costs (they are bytes to the SDK and to protobuf, and what the host's encoder turns into six each), and
// a line of 4 KB and one of 1 MiB. Each shape builds line i of a stream, content only, and its lines differ from
// one another, so that nothing is cached by luck.

// logShape is a kind of line, and how many of them a batch carries.
type logShape struct {
	name string
	// lines is how many lines of the shape a batch holds: a hundred, as the SDK seals it, and one for a line that
	// alone reaches the bytes of a batch.
	lines   int
	content func(i int) []byte
}

// padded repeats filler after head until the content is size bytes long.
func padded(head string, size int, filler string) []byte {
	var b bytes.Buffer
	b.Grow(size)
	b.WriteString(head)
	for b.Len() < size {
		b.WriteString(filler)
	}
	return b.Bytes()[:size]
}

// logShapes are the shapes of the comparison suite.
func logShapes() []logShape {
	return []logShape{
		{name: "plain-120B", lines: 100, content: func(i int) []byte {
			return padded(fmt.Sprintf("GET /api/v1/orders/%06d 200 ", i), 120, "served from the cache for the caller ")
		}},
		{name: "json-167B", lines: 100, content: func(i int) []byte {
			head := fmt.Sprintf(`{"level":"info","ts":"2026-01-01T00:00:00Z","n":%06d,"msg":"`, i)
			tail := `","status":200}`
			body := padded(head, 167-len(tail), "processed batch of orders ")
			return append(body, tail...)
		}},
		{name: "escapes-120B", lines: 100, content: func(i int) []byte {
			return padded(fmt.Sprintf(`<a href="/o/%06d">x</a> & `, i), 120, `<b>1 < 2 && 3 > 2</b> & `)
		}},
		{name: "4KB", lines: 100, content: func(i int) []byte {
			return padded(fmt.Sprintf("payload %06d ", i), 4<<10, "lorem ipsum dolor sit amet ")
		}},
		{name: "1MiB", lines: 1, content: func(i int) []byte {
			return padded(fmt.Sprintf("payload %06d ", i), 1<<20, "lorem ipsum dolor sit amet ")
		}},
	}
}

// timestampPrefix is how a stream that was asked for timestamps starts a line.
const timestampPrefix = "2026-01-01T00:00:00.123456789Z "

// streamOf is lines of the shape as a stream gives them: each starts with a timestamp and ends with a line
// break, and the whole is about size bytes (at least one line). A line of 1 MiB or more is cut to the bytes that a
// line may have, the timestamp included, so that it reaches the reader as one line.
func (s logShape) streamOf(size int) ([]byte, int) {
	var b bytes.Buffer
	var count int
	for i := 0; b.Len() < size || i == 0; i++ {
		content := s.content(i)
		room := MaxLineBytes - len(timestampPrefix)
		if len(content) > room {
			content = content[:room]
		}
		b.WriteString(timestampPrefix)
		b.Write(content)
		b.WriteByte('\n')
		count++
	}
	return b.Bytes(), count
}

// batch is a batch of the shape as the SDK sends it: the entry of one source and the lines of its first batch.
func (s logShape) batch() *LogLineBatch {
	b := &LogLineBatch{
		Sources: []SourceEntry{{
			N: 1, Ref: SourceRef{ID: "pod-1"}, Label: "pod-1/main",
			Labels: map[string]string{"pod": "pod-1", "container": "main", "node": "node-1"},
		}},
		Lines: make([]LogLine, s.lines),
	}
	for i := range b.Lines {
		content := s.content(i)
		if len(content) > MaxBatchBytes {
			content = content[:MaxBatchBytes]
		}
		b.Lines[i] = LogLine{
			N: 1, TimestampMicros: 1_767_225_600_123_456 + int64(i), Content: content, Origin: LogLineOriginCurrent,
		}
	}
	return b
}
