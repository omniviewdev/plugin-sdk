package logs

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// FuzzBatchFrames is the whole path of a source's bytes: whatever the source wrote, the frames that it becomes are
// valid with the tables of their session, are inside the budgets of the wire, hold no byte that the body rule refuses,
// and hold every body byte that the rule keeps.
func FuzzBatchFrames(f *testing.F) {
	for _, seed := range []string{
		"", "plain\n", "2026-01-01T00:00:00Z ERROR boom\r\nnext", "\x1b[31mred\x1b[0m \x1b]0;t\x07 \xff\xfe\n",
		"a\u200db\u202ec\u2028d\x00e\x7f\u0085f\n", "\x1b[1;31m" + string(bytes.Repeat([]byte("x"), 120)) + "\n",
	} {
		f.Add([]byte(seed), uint8(3))
	}
	f.Fuzz(func(t *testing.T, in []byte, rowsPerBatch uint8) {
		opts := Options{sizes: defaultSizes()}
		opts.sizes.line, opts.sizes.body, opts.sizes.chunkRows = 64, 64, int(rowsPerBatch%7)+1
		var c collector
		require.NoError(t, ReadSource(t.Context(), io.NopCloser(bytes.NewReader(in)), opts, c.deliver))

		var batcher Batcher
		intro := &Introduction{
			Source: 1, ID: "s", Subject: 1, NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod")},
		}
		var batches []Batch
		for _, chunk := range c.all() {
			batches = append(batches, batcher.AddChunk(chunk, 1, signals.OriginCurrent, intro, epoch)...)
			intro = nil
		}
		if last, ok := batcher.Take(); ok {
			batches = append(batches, last)
		}

		var (
			num                      Numbering
			tables                   signals.SessionTables
			seq                      uint64
			subjects, sources, lines int
		)
		for _, batch := range batches {
			seq++
			next := signals.Stream{Seq: seq, FirstSubject: uint32(subjects), FirstSource: uint32(sources)}
			frame, err := batch.Frame(next, &num)
			require.NoError(t, err)
			require.NoError(t, frame.Validate(&tables))
			require.NoError(t, tables.Add(&frame))
			require.LessOrEqual(t, len(batch.Lines), signals.MaxBatchRows)
			admitted(t, frame)
			for row := range frame.Rows {
				requireCleanBody(t, frame.Fields[1].Bytes(row))
			}
			subjects += len(frame.Meta.Subjects)
			sources += len(frame.Meta.Sources)
			lines += frame.Rows
		}
		var rows int
		for _, chunk := range c.all() {
			rows += len(chunk.Rows)
		}
		require.Equal(t, rows, lines, "every row that was read is in a frame")
	})
}
