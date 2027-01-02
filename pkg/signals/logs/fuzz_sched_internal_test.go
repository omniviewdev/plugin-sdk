package logs

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// requireEngineConsistent checks what the engine promises about its own state, whatever was done to it.
func requireEngineConsistent(t *testing.T, e *engine) {
	t.Helper()
	require.Len(t, e.holdSet, e.holders)
	require.LessOrEqual(t, e.active(), e.cfg.Limit, "the sources that stream fit the limit")
	require.LessOrEqual(t, len(e.nodes), MaxSources)
	var stopping, selected, pinsWaiting int
	counted := make(map[signals.SourceState]int, stateKinds)
	for ref, n := range e.nodes {
		require.Equal(t, ref, n.src.Ref)
		counted[n.state]++
		if n.stopping {
			stopping++
			require.True(t, n.slot, "a source that is being stopped holds its slot until its reader returns")
		}
		if n.selected && !n.removed {
			selected++
		}
		require.Equal(t, n.slot, e.holdSetHas(n))
		if n.heapIdx >= 0 {
			require.Same(t, n, e.waiting.nodes[n.heapIdx])
			require.Equal(t, signals.StateWaiting, n.state)
			if n.pinned {
				pinsWaiting++
			}
		}
		if n.dlIdx >= 0 {
			require.Same(t, n, e.deadlines.nodes[n.dlIdx])
			require.False(t, n.retryAt.IsZero())
			require.True(t, n.slot)
		}
		if n.queued {
			require.True(t, n.slot)
		}
	}
	require.Equal(t, stopping, e.stoppingN)
	require.Equal(t, selected, e.nSelected)
	require.Equal(t, pinsWaiting, e.pins)
	for state, n := range counted {
		require.Equal(t, n, e.counts[state], string(state))
	}
	require.Len(t, e.waiting.nodes, e.waiting.Len())
	require.GreaterOrEqual(t, e.br.run, 0)
}

func (e *engine) holdSetHas(n *node) bool {
	_, ok := e.holdSet[n]
	return ok
}

// FuzzEngine drives the engine with any order of what can happen to it, and holds it to its own promises.
//
//nolint:gocognit // One property after another, over the state that each step left.
func FuzzEngine(f *testing.F) {
	f.Add([]byte{0, 0, 1, 0x30, 2, 0, 4, 0, 7, 10, 2, 0, 3, 0}, true)
	f.Add([]byte{0, 0, 0, 1, 0, 2, 0, 3, 1, 0x10, 1, 0x11, 1, 0x32, 1, 0x13, 5, 0, 5, 1, 5, 2, 8, 1, 7, 50}, false)
	f.Add([]byte{0, 0, 1, 0x10, 6, 0, 2, 0, 4, 0, 7, 255, 6, 0, 9, 0}, true)
	f.Fuzz(func(t *testing.T, ops []byte, follow bool) {
		now := epoch
		e := newEngine(engineConfig{
			Now: func() time.Time { return now }, Jitter: identity, Follow: follow, Limit: 3, Ceiling: 8, TailBudget: 100,
		})
		gens := map[SourceRef]uint64{}
		const refs = 8
		for i := 0; i+1 < len(ops); i += 2 {
			op, arg := ops[i]%10, ops[i+1]
			ref := SourceRef(arg%refs + 1)
			id := "s" + strconv.Itoa(int(ref))
			switch op {
			case 0:
				_ = e.add(Source{
					Ref: ref, ID: id, Rank: []int64{int64(arg >> 4)}, Intro: Introduction{Source: ref, ID: id, Subject: 1},
				})
			case 1:
				e.want(SourceWant{Ref: ref, Selected: arg&0x10 != 0, Pinned: arg&0x20 != 0})
			case 2:
				if gens[ref] != 0 {
					e.opened(ref, gens[ref], arg&0x80 != 0)
				}
			case 3, 4, 5, 6:
				errs := map[byte]error{3: nil, 4: errTransient, 5: errGone, 6: ErrResumeCut}
				if gens[ref] != 0 {
					e.delivered(ref, gens[ref], int64(arg))
					e.done(ref, gens[ref], errs[op])
					gens[ref] = 0
				}
			case 7:
				now = now.Add(time.Duration(arg) * 100 * time.Millisecond)
				e.tick(now)
			case 8:
				e.setLimit(int(arg % 10))
			case 9:
				e.remove(ref)
			}
			for _, a := range e.take() {
				if a.kind == actStart {
					require.NotZero(t, a.gen)
					gens[a.ref] = a.gen
				}
			}
			requireEngineConsistent(t, e)
			if at, ok := e.deadline(); ok {
				_ = at
			}
		}
	})
}

// FuzzValidateResume holds ValidateResume to what it says: a resume that it accepts is one that every point of which is
// valid and none repeats a source, and one that it refuses is refused in its own words.
func FuzzValidateResume(f *testing.F) {
	f.Add([]byte("a\x01\x01"), uint8(0))
	f.Add([]byte("a\x00\x01b\x01\x01"), uint8(1))
	f.Add([]byte("\xff\x01\x01a\x01\xff"), uint8(2))
	f.Fuzz(func(t *testing.T, data []byte, shape uint8) {
		var points []ResumePoint
		for i := 0; i+2 < len(data) && len(points) < 40; i += 3 {
			id := string(data[i : i+1])
			if shape&1 != 0 {
				id = strings.Repeat(id, 1+int(shape>>1)%3)
			}
			after := int64(data[i+1]) - 1
			if shape&0x80 != 0 {
				after = signals.MaxSafeInt - after
			}
			points = append(points, ResumePoint{ID: id, After: after, SkipAt: int(data[i+2]) * 6})
		}
		err := ValidateResume(points)
		if err != nil {
			require.Contains(t, []error{ErrResumeTooMany, ErrResumeID, ErrResumeTime, ErrResumeSkip, ErrResumeTwice}, err)
			require.NoError(t, errors.Unwrap(err), "a refusal wraps nothing that could hold what was sent")
			return
		}
		seen := map[string]bool{}
		for _, p := range points {
			require.True(t, validSourceID(p.ID))
			require.False(t, seen[p.ID])
			seen[p.ID] = true
			require.True(t, p.After >= 1 && p.After <= signals.MaxSafeInt)
			require.True(t, p.SkipAt >= 1 && p.SkipAt <= ResumeMaxLines)
		}
		e := newEngine(engineConfig{Now: func() time.Time { return epoch }, Limit: 1, Ceiling: 1, Resume: points})
		require.Len(t, e.resumeByID, len(points))
	})
}
