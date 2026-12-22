package logs

import (
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// What the host gives back of where a source stopped is not trusted: a point is checked before it is used, the number
// of points is checked before anything is allocated for them, and a refusal says what was wrong and not what was sent.

func TestAValidResumeIsAccepted(t *testing.T) {
	require.NoError(t, ValidateResume(nil))
	require.NoError(t, ValidateResume([]ResumePoint{
		{ID: "a", After: 1, SkipAt: 1},
		{ID: "pod/web-1/main", After: signals.MaxSafeInt, SkipAt: ResumeMaxLines},
		{ID: strings.Repeat("é", signals.MaxSourceIDBytes/2), After: 1_767_225_600_000_000, SkipAt: 3},
	}))
}

func TestAResumeThatIsNotValidIsRefusedWithoutEchoingIt(t *testing.T) {
	const secret = "SECRETSECRET"
	for name, tc := range map[string]struct {
		points []ResumePoint
		want   error
	}{
		"no id": {[]ResumePoint{{After: 1, SkipAt: 1}}, ErrResumeID},
		"an id too long": {
			[]ResumePoint{{ID: secret + strings.Repeat("x", signals.MaxSourceIDBytes), After: 1, SkipAt: 1}}, ErrResumeID,
		},
		"an id not UTF-8":     {[]ResumePoint{{ID: secret + "\xff", After: 1, SkipAt: 1}}, ErrResumeID},
		"an id with a escape": {[]ResumePoint{{ID: secret + "\x1b[8m", After: 1, SkipAt: 1}}, ErrResumeID},
		"an id with a NUL":    {[]ResumePoint{{ID: secret + "\x00", After: 1, SkipAt: 1}}, ErrResumeID},
		"an id with a format": {[]ResumePoint{{ID: secret + "\u202e", After: 1, SkipAt: 1}}, ErrResumeID},
		"a zero time":         {[]ResumePoint{{ID: secret, After: 0, SkipAt: 1}}, ErrResumeTime},
		"a negative time":     {[]ResumePoint{{ID: secret, After: -1, SkipAt: 1}}, ErrResumeTime},
		"a time past a frame": {[]ResumePoint{{ID: secret, After: signals.MaxSafeInt + 1, SkipAt: 1}}, ErrResumeTime},
		"no lines at a time":  {[]ResumePoint{{ID: secret, After: 1, SkipAt: 0}}, ErrResumeSkip},
		"a negative count":    {[]ResumePoint{{ID: secret, After: 1, SkipAt: -1}}, ErrResumeSkip},
		"too many lines":      {[]ResumePoint{{ID: secret, After: 1, SkipAt: ResumeMaxLines + 1}}, ErrResumeSkip},
		"a source twice": {
			[]ResumePoint{{ID: secret, After: 1, SkipAt: 1}, {ID: secret, After: 2, SkipAt: 1}}, ErrResumeTwice,
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateResume(tc.points)
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), secret)
			require.NotContains(t, err.Error(), "\x1b")
		})
	}
}

// The bound on the number of points is checked before anything is allocated for them.
func TestAResumeOfTooManyPointsIsRefusedBeforeItIsRead(t *testing.T) {
	points := make([]ResumePoint, MaxResumePoints+1) // every point is empty: not valid, and not read
	var err error
	allocs := testing.AllocsPerRun(5, func() { err = ValidateResume(points) })
	require.ErrorIs(t, err, ErrResumeTooMany)
	require.Zero(t, allocs)
}

func TestTheStateOfAResumeIsBoundedByTheSourcesOfASession(t *testing.T) {
	require.Equal(t, MaxSources, MaxResumePoints)
	ok := make([]ResumePoint, MaxResumePoints)
	for i := range ok {
		ok[i] = ResumePoint{ID: "s" + strconv.Itoa(i), After: 1, SkipAt: 1}
	}
	require.NoError(t, ValidateResume(ok))
}

// The skipper, for the lines of a resumed stream.

func filterAll(k *skipper, lines []tsLine) ([]int64, []bool, bool) {
	var kept []int64
	var gaps []bool
	for _, l := range lines {
		keep, gap, c := k.filter(l.ts, l.size)
		if c {
			return kept, gaps, true
		}
		if keep {
			kept, gaps = append(kept, l.ts), append(gaps, gap)
		}
	}
	return kept, gaps, false
}

type tsLine = struct {
	ts   int64
	size int
}

func TestTheSkipperDropsTheLinesThatWereDeliveredAndKeepsTheRest(t *testing.T) {
	k := &skipper{after: 20, skipAt: 2}
	kept, gaps, cut := filterAll(k, []tsLine{{10, 5}, {20, 5}, {20, 5}, {30, 5}, {40, 5}})
	require.False(t, cut)
	require.Equal(t, []int64{30, 40}, kept)
	require.Equal(t, []bool{false, false}, gaps)
}

func TestTheSkipperKeepsTheLinesAtTheResumePointThatWereNotDelivered(t *testing.T) {
	k := &skipper{after: 20, skipAt: 1}
	kept, _, cut := filterAll(k, []tsLine{{10, 5}, {20, 5}, {20, 5}, {20, 5}, {30, 5}})
	require.False(t, cut)
	require.Equal(t, []int64{20, 20, 30}, kept, "one line at 20 was delivered, the next two were not")
}

func TestTheSkipperSaysGapWhenTheStreamStartedAfterThePoint(t *testing.T) {
	k := &skipper{after: 20, skipAt: 3}
	kept, gaps, cut := filterAll(k, []tsLine{{20, 5}, {30, 5}, {40, 5}})
	require.False(t, cut)
	require.Equal(t, []int64{30, 40}, kept)
	require.Equal(t, []bool{true, false}, gaps, "one of the three lines at the point came, and then a later one")
}

func TestTheSkipperCutsAtALineWithoutATime(t *testing.T) {
	_, _, cut := filterAll(&skipper{after: 20, skipAt: 1}, []tsLine{{10, 5}, {0, 5}})
	require.True(t, cut)
}

func TestTheSkipperCutsAfterTheBoundOnLines(t *testing.T) {
	k := &skipper{after: 5000, skipAt: 1}
	var lines []tsLine
	for i := range ResumeMaxLines + 1 {
		lines = append(lines, tsLine{int64(i + 1), 1})
	}
	kept, _, cut := filterAll(k, lines)
	require.True(t, cut, "more than %d lines before the point", ResumeMaxLines)
	require.Empty(t, kept)
	require.Equal(t, ResumeMaxLines, k.lines)
}

func TestTheSkipperCutsAfterTheBoundOnBytes(t *testing.T) {
	k := &skipper{after: 5000, skipAt: 1}
	_, _, cut := filterAll(k, []tsLine{{1, ResumeMaxBytes}, {2, 1}})
	require.True(t, cut)
	require.Equal(t, ResumeMaxBytes, k.bytes)
}

func TestTheSkipperKeepsEverythingOnceItIsDone(t *testing.T) {
	k := &skipper{after: 20, skipAt: 1}
	_, _, _ = filterAll(k, []tsLine{{20, 5}, {30, 5}})
	kept, gaps, cut := filterAll(k, []tsLine{{0, 5}, {1, 5}})
	require.False(t, cut)
	require.Equal(t, []int64{0, 1}, kept)
	require.Equal(t, []bool{false, false}, gaps)
}

// A resumed stream that replays what was delivered repeats no line.
func TestAResumeRepeatsNoLine(t *testing.T) {
	stream := "1970-01-01T00:00:00.000010Z one\n" +
		"1970-01-01T00:00:00.000020Z two\n" +
		"1970-01-01T00:00:00.000020Z two again\n" +
		"1970-01-01T00:00:00.000030Z three\n" +
		"1970-01-01T00:00:00.000040Z four\n"
	for name, tc := range map[string]struct {
		skipAt int
		want   []string
	}{
		"both lines at the point delivered": {2, []string{"three", "four"}},
		"one of them delivered":             {1, []string{"two again", "three", "four"}},
	} {
		t.Run(name, func(t *testing.T) {
			k := &skipper{after: 20, skipAt: tc.skipAt}
			var c collector
			require.NoError(t, ReadSource(t.Context(), io.NopCloser(strings.NewReader(stream)),
				Options{Filter: k.filter}, c.deliver))
			_, bodies := c.rows()
			require.Equal(t, tc.want, bodies)
		})
	}
}
