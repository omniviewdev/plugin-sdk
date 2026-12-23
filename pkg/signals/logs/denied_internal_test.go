package logs

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// Asking again does not give a permission: a source that was refused fails at once.
func TestADeniedSourceFailsAtOnce(t *testing.T) {
	class, permanent := classifyFailure(signals.Denied(nil))
	require.Equal(t, "denied", class)
	require.True(t, permanent)
}

// What a typed failure wraps is the provider's own: the failure is judged by its kind, and nothing in its cause ends,
// resumes or holds a source, or reaches a line.
func TestATypedFailureIsJudgedBeforeWhatItWraps(t *testing.T) {
	causes := map[string]error{
		"a resume cut":   ErrResumeCut,
		"not ready":      ErrSourceNotReady,
		"an ended error": EndedError{Reason: "c4n4ry"},
		"an end":         io.EOF,
	}
	kinds := map[string]func(error) error{
		"denied": signals.Denied, "notFound": signals.NotFound, "unsupported": signals.Unsupported,
		"invalid": signals.Invalid,
	}
	for cause, wrapped := range causes {
		for class, typed := range kinds {
			r := newRig(t)
			ref := r.addWanted("a")
			require.Equal(t, []string{"a"}, r.startedIDs())
			r.end(ref, typed(wrapped))
			require.Equal(t, signals.StateFailed, r.e.nodes[ref].state, "%s of %s", class, cause)
			require.Equal(t, class, r.e.nodes[ref].failClass, "%s of %s", class, cause)
			require.NotContains(t, strings.Join(r.lines(ref), " "), "c4n4ry", "%s of %s", class, cause)

			err := ReadSource(t.Context(), io.NopCloser(iotest.ErrReader(typed(wrapped))), Options{},
				func(context.Context, *Chunk) error { return nil })
			require.Error(t, err, "%s of %s is a failure of the read", class, cause)
		}
	}
}

// A read that no source allows says that it was denied, and not that it was cut short.
func TestAReadThatEverySourceDeniesIsDenied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for name, c := range map[string]struct {
			texts  map[string]string
			denies bool
		}{
			"every source": {map[string]string{}, true},
			"one of two":   {map[string]string{"b": lines("b", 1, 2)}, false},
		} {
			l := tailService(t, newFakeClock(), c.texts, pod("a", map[string]string{"namespace": "ns"}))
			open := l.kinds["pod"].Open
			l.kinds["pod"] = Kind{Open: func(ctx context.Context, req OpenRequest) (io.ReadCloser, error) {
				if req.Source.ID == "a" {
					return nil, signals.Denied(nil)
				}
				return open(ctx, req)
			}}
			resp, err := l.Query(t.Context(), rowsQuery(10, signals.OrderNewestFirst, ""))
			if c.denies {
				require.Equal(t, signals.FailDenied, signals.ProviderErrorKindOf(err), "%s: %v", name, err)
				continue
			}
			require.NoError(t, err, name)
			require.Len(t, bodiesOf(resp), 2, name)
			require.True(t, resp.Frames[0].Meta.Truncated.Truncated, name)
		}
	})
}

// refusedOnce fails its first read and then ends.
type refusedOnce struct {
	err   error
	asked bool
}

func (r *refusedOnce) Read([]byte) (int, error) {
	if r.asked {
		return 0, io.EOF
	}
	r.asked = true
	return 0, r.err
}

// The scan asks its own control error of the reader too, and not of what a typed failure wraps.
func TestATypedFailureThatWrapsAFullBufferIsAFailure(t *testing.T) {
	err := ReadSource(t.Context(), io.NopCloser(&refusedOnce{err: signals.Denied(bufio.ErrBufferFull)}), Options{},
		func(context.Context, *Chunk) error { return nil })
	require.Equal(t, signals.FailDenied, signals.ProviderErrorKindOf(err), "%v", err)
}
