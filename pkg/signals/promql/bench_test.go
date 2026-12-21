package promql_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql"
)

// matrixBody is the answer to a range query of one series of points samples, one every 15 seconds at a time that has
// milliseconds, with a gap every 100th point. This and gridBody are made here and not recorded, so that the
// repository does not hold a quarter of a megabyte of them.
func matrixBody(points int) []byte {
	var b strings.Builder
	b.Grow(points*24 + 128)
	b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"pod_cpu",` +
		`"namespace":"default","pod":"pod-a"},"values":[`)
	for i := range points {
		if i > 0 {
			b.WriteByte(',')
		}
		value := strconv.FormatFloat(float64(i%1000)/8+0.015625, 'f', -1, 64)
		if i%100 == 99 {
			value = "NaN"
		}
		at := strconv.FormatInt(1_700_000_000+int64(i)*15, 10) + `.` + strconv.Itoa(100+i%900)
		b.WriteString(`[` + at + `,"` + value + `"]`)
	}
	b.WriteString(`]}]}}`)
	return []byte(b.String())
}

// gridBody is the answer to a range query of one series of points samples on a grid of 15 seconds from start, with a
// gap every 100th point.
func gridBody(points int) []byte {
	var b strings.Builder
	b.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"__name__":"pod_cpu",` +
		`"namespace":"default","pod":"pod-a"},"values":[`)
	for i := range points {
		if i > 0 {
			b.WriteByte(',')
		}
		value := strconv.FormatFloat(float64(i%1000)/8+0.015625, 'f', -1, 64)
		if i%100 == 99 {
			value = "NaN"
		}
		b.WriteString(`[` + strconv.FormatInt(1_700_000_000+int64(i)*15, 10) + `,"` + value + `"]`)
	}
	b.WriteString(`]}]}}`)
	return []byte(b.String())
}

// vectorBody is the answer to a current read of subjects pods, one series each.
func vectorBody(names []string) []byte {
	var body strings.Builder
	body.WriteString(`{"status":"success","data":{"resultType":"vector","result":[`)
	for i, name := range names {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`{"metric":{"__name__":"pod_cpu","namespace":"default","pod":"` + name +
			`"},"value":[1700000000.5,"0.25"]}`)
	}
	body.WriteString(`]}}`)
	return []byte(body.String())
}

// benchDecode decodes the body again and again, and requires that it comes out as one frame.
func benchDecode(b *testing.B, body []byte, request promql.Request) {
	b.Helper()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		frames, err := promql.Decode(body, request)
		if err != nil || len(frames) != 1 {
			b.Fatal("the answer was not decoded")
		}
	}
}

func BenchmarkDecode(b *testing.B) {
	const points = signals.MaxPoints
	b.Run("10000points", func(b *testing.B) {
		request := requestFor(rangeOf(start, start+int64(points-1)*step, step), "pod-a")
		benchDecode(b, gridBody(points), request)
	})
	b.Run("10000ownpoints", func(b *testing.B) {
		request := requestFor(rangeOf(start, start+int64(points)*step, 0), "pod-a")
		benchDecode(b, matrixBody(points), request)
	})
	b.Run("256subjects", func(b *testing.B) {
		names := make([]string, signals.MaxSubjects)
		for i := range names {
			names[i] = "pod-" + strconv.Itoa(i)
		}
		benchDecode(b, vectorBody(names), requestFor(currentAt(start, 0), names...))
	})
}

// The number of allocations of a decode does not grow with the points of the answer: a point costs no allocation but
// the growth of a column, and the columns are made once for the points that the series has.
func TestAPointCostsNoAllocation(t *testing.T) {
	allocations := func(points int) float64 {
		body := gridBody(points)
		request := requestFor(rangeOf(start, start+int64(points-1)*step, step), "pod-a")
		return testing.AllocsPerRun(5, func() {
			if frames, err := promql.Decode(body, request); err != nil || len(frames) != 1 || frames[0].Rows != points {
				t.Fatal("the answer was not decoded")
			}
		})
	}
	few, many := allocations(100), allocations(signals.MaxPoints)
	require.InDelta(t, few, many, 4, "100 points cost %v allocations and 10,000 cost %v", few, many)
}
