package logs

import (
	"bytes"
	"fmt"
	"math"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// podSubject is the subject of the pod with the name given, reached through the connection "prod".
func podSubject(name string) resourcev2.Subject {
	incarnation := "uid-" + name
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: name,
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
			},
			Incarnation: &incarnation,
		},
	}
}

// appendBody appends src to dst with the body rule applied, whole, and reports whether the rule changed anything. A
// body that it does not change is appended as it is. It allocates only when dst has no room. It is the rule in one
// call, which the readers of the package apply a piece at a time.
func appendBody(dst, src []byte) ([]byte, bool) {
	from := signals.LogBodyChange(src)
	if from == len(src) {
		return append(dst, src...), false
	}
	dst = append(dst, src[:from]...)
	dst, _ = signals.AppendLogBodyRepaired(dst, src, from, math.MaxInt/2)
	return dst, true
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

// logShape is a kind of line, and how many of them a batch carries. The shapes are those of the logs v2 benchmarks, so
// that the comparison suite pairs a benchmark of the port with the benchmark of logs v2 that has its name.
type logShape struct {
	name    string
	lines   int
	content func(i int) []byte
}

func logShapes() []logShape {
	return []logShape{
		{name: "plain-120B", lines: 100, content: func(i int) []byte {
			return padded(fmt.Sprintf("GET /api/v1/orders/%06d 200 ", i), 120, "served from the cache for the caller ")
		}},
		{name: "json-167B", lines: 100, content: func(i int) []byte {
			head := fmt.Sprintf(`{"level":"info","ts":"2026-01-01T00:00:00Z","n":%06d,"msg":"`, i)
			tail := `","status":200}`
			return append(padded(head, 167-len(tail), "processed batch of orders "), tail...)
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

// streamOf is lines of the shape as a stream gives them: each starts with a timestamp and ends with a line break, and
// the whole is about size bytes (at least one line). A line of 1 MiB or more is cut to the bytes that a line may have,
// the timestamp included, so that it reaches the reader as one line.
func (s logShape) streamOf(size int) ([]byte, int) {
	var b bytes.Buffer
	var count int
	for i := 0; b.Len() < size || i == 0; i++ {
		content := s.content(i)
		if room := MaxLineBytes - len(timestampPrefix); len(content) > room {
			content = content[:room]
		}
		b.WriteString(timestampPrefix)
		b.Write(content)
		b.WriteByte('\n')
		count++
	}
	return b.Bytes(), count
}
