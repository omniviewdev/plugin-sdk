package metric

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	metricpb "github.com/omniviewdev/plugin-sdk/proto/v1/metric"
)

// seriesPoints is the length of the series of the size and speed benchmarks: the most points the finite path
// carries in a response (MaxFinitePoints).
const seriesPoints = 10_000

// seriesTime is the time of point i of a series at a step of 15 seconds: "aligned" has none of a second's
// fraction, as a query against a step that Prometheus evaluates, and "milli" has the milliseconds that a
// Prometheus sample's time carries.
func seriesTime(shape string, i int) time.Time {
	at := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * 15 * time.Second)
	if shape == "milli" {
		at = at.Add(123 * time.Millisecond)
	}
	return at
}

// seriesValue is the value of point i: a double takes eight bytes whatever it is.
func seriesValue(i int) float64 { return 0.25 + float64(i%97)/389 }

// legacySeries is a series of the legacy protocol: a time series of seriesPoints data points, each with the
// labels given (the points of a series usually carry none: the series does).
func legacySeries(shape string, labels map[string]string) *TimeSeries {
	series := &TimeSeries{
		MetricID:   "cpu",
		Labels:     map[string]string{"pod": "api-7d9c8b5f5-x1"},
		DataPoints: make([]DataPoint, seriesPoints),
	}
	for i := range series.DataPoints {
		series.DataPoints[i] = DataPoint{Timestamp: seriesTime(shape, i), Value: seriesValue(i), Labels: labels}
	}
	return series
}

// finiteSeries is a series of the finite protocol: a response with one result of seriesPoints points.
func finiteSeries(shape string) *ResourceMetricsResponse {
	observed := seriesTime(shape, seriesPoints)
	result := ResourceMetricResult{
		ResourceToken: "pod", MetricID: "cpu", Status: "ok", Points: make([]ResourceMetricPoint, seriesPoints),
		ObservedAt: &observed, Window: 15 * time.Second, IdentityScope: "incarnation",
	}
	for i := range result.Points {
		value := seriesValue(i)
		result.Points[i] = ResourceMetricPoint{Time: seriesTime(shape, i), Value: &value}
	}
	return &ResourceMetricsResponse{Results: []ResourceMetricResult{result}, Complete: true}
}

// seriesEncoding is a series of seriesPoints points in one protocol, set up before the timer starts: how it is
// marshalled, and how bytes of it are unmarshalled and converted back. What unmarshal makes is kept in the
// encoding, so that the work is not made away with.
type seriesEncoding struct {
	name      string
	marshal   func() ([]byte, error)
	unmarshal func([]byte) error
}

// legacyEncoding is the series of the legacy protocol, with the labels given on each of its points.
func legacyEncoding(shape string, labels map[string]string) seriesEncoding {
	series := legacySeries(shape, labels)
	kept := new(TimeSeries)
	return seriesEncoding{
		name: "legacy-" + shape + fmt.Sprintf("-labels=%d", len(labels)),
		marshal: func() ([]byte, error) {
			return proto.Marshal(series.ToProto())
		},
		unmarshal: func(wire []byte) error {
			var decoded metricpb.TimeSeries
			if err := proto.Unmarshal(wire, &decoded); err != nil {
				return err
			}
			*kept = TimeSeriesFromProto(&decoded)
			return nil
		},
	}
}

// finiteEncoding is the series of the finite protocol.
func finiteEncoding(shape string) seriesEncoding {
	response := finiteSeries(shape)
	query := finiteTestQuery()
	query.Shape = "range"
	query.StartTime, query.EndTime, query.Step = seriesTime(shape, 0), seriesTime(shape, seriesPoints), 15*time.Second
	kept := new(*ResourceMetricsResponse)
	return seriesEncoding{
		name: "finite-" + shape,
		marshal: func() ([]byte, error) {
			return proto.Marshal(finiteResponseToProto(response))
		},
		unmarshal: func(wire []byte) error {
			var decoded metricpb.ResourceMetricsResponse
			if err := proto.Unmarshal(wire, &decoded); err != nil {
				return err
			}
			out, err := finiteResponseFromProto(query, &decoded)
			*kept = out
			return err
		},
	}
}

// BenchmarkSeriesProto records what a series of 10,000 points costs on the wire of the protocols that carry one
// today: the legacy time series (a message for every data point, with its timestamp as a message of its own and
// its label map) and the finite response (a message for every point, the value optional). Each reports the bytes
// of the series on the wire for a point (wire-B/point) and the time of a point, for the conversion from the SDK's
// types and the marshalling ("marshal"), and for the unmarshalling and the conversion back ("unmarshal").
//
//	go test ./pkg/v1/metric -run '^$' -bench '^BenchmarkSeriesProto$' -benchtime 500ms -count 5
func BenchmarkSeriesProto(b *testing.B) {
	two := map[string]string{"pod": "api-7d9c8b5f5-x1", "container": "api"}
	encodings := []seriesEncoding{
		legacyEncoding("aligned", nil),
		legacyEncoding("milli", nil),
		legacyEncoding("milli", two),
		finiteEncoding("aligned"),
		finiteEncoding("milli"),
	}
	for _, e := range encodings {
		wire, err := e.marshal()
		if err != nil {
			b.Fatal(err)
		}
		for _, step := range []string{"marshal", "unmarshal"} {
			b.Run(step+"/"+e.name, func(b *testing.B) { benchmarkSeriesStep(b, e, step, wire) })
		}
	}
}

// benchmarkSeriesStep times one step of an encoding on its wire bytes.
func benchmarkSeriesStep(b *testing.B, e seriesEncoding, step string, wire []byte) {
	b.SetBytes(int64(len(wire)))
	b.ReportAllocs()
	var marshalled []byte
	for b.Loop() {
		if step == "marshal" {
			out, err := e.marshal()
			if err != nil {
				b.Fatal(err)
			}
			marshalled = out
		} else if err := e.unmarshal(wire); err != nil {
			b.Fatal(err)
		}
	}
	runtime.KeepAlive(marshalled)
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*seriesPoints), "ns/point")
	b.ReportMetric(float64(len(wire))/seriesPoints, "wire-B/point")
}
