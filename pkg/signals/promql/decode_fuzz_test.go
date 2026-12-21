package promql_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql"
)

// FuzzDecode decodes any body for each way of reading, and requires that it never panics, that it returns frames or a
// typed refusal and not both, that every frame it returns is valid, and that no number of a frame is a gap.
func FuzzDecode(f *testing.F) {
	files, err := filepath.Glob(filepath.Join("testdata", "*.json"))
	require.NoError(f, err)
	require.NotEmpty(f, files)
	for _, file := range files {
		body, readErr := os.ReadFile(file)
		require.NoError(f, readErr)
		f.Add(body)
	}
	f.Add([]byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[0,"0"]]}]}}`))
	f.Add([]byte(`{"status":"success","data":{"resultType":"vector","result":[` +
		`{"metric":{"pod":"pod-a"},"value":[1.5,"-0"]}]}}`))
	f.Add([]byte(`[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[`))
	f.Add([]byte(`{"a":"\ud800\u`))

	requests := []promql.Request{
		requestFor(currentAt(start, 0), "pod-a", "pod-b", "pod-c", "pod-d"),
		requestFor(currentAt(start+100_000_000, time.Minute), "pod-a", "pod-b"),
		requestFor(rangeOf(start, start+4*step, step), "pod-a", "pod-b"),
		requestFor(rangeOf(start, start+60_000_000, 0), "pod-a", "pod-b"),
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		for i := range requests {
			frames, decodeErr := promql.Decode(body, requests[i])
			if decodeErr != nil {
				var refused *promql.Error
				require.ErrorAs(t, decodeErr, &refused)
				require.Nil(t, frames, "a refusal returns no frame")
				continue
			}
			require.NotEmpty(t, frames, "an answer is frames, or it is refused")
			for j := range frames {
				require.NoError(t, frames[j].Validate(nil), "request %d, frame %d", i, j)
				requireFinite(t, &frames[j])
			}
		}
	})
}

func requireFinite(t *testing.T, f *signals.Frame) {
	t.Helper()
	for i := range f.Fields {
		for _, v := range f.Fields[i].Numbers {
			require.False(t, isGap(v), "a number of a frame is finite")
		}
	}
}
