package promql

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const (
	from     = 1_700_000_000_000_000
	stepSize = 15_000_000
)

// podRequest is the request of a range for the pods pod-0 to pod-(n-1), whose series are matched by their pod label.
func podRequest(pods int, window signals.ReadWindow) Request {
	subjects := make([]signals.QuerySubject, pods)
	for i := range subjects {
		id := "pod-" + strconv.Itoa(i)
		subjects[i] = signals.QuerySubject{PluginID: "kubernetes", Subject: resourcev2.Subject{
			Route: resourcev2.AccessRoute{Connection: "prod"},
			Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: id,
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
			}},
		}}
	}
	return Request{
		Source:   signals.Source{PluginID: "kubernetes", ConnectionID: "prod", Native: true},
		Signal:   "pod.cpu",
		Window:   window,
		Subjects: subjects,
		Match: func(labels []signals.Label) (int, bool) {
			for i := range labels {
				if labels[i].Key == "pod" {
					n, err := strconv.Atoi(strings.TrimPrefix(labels[i].Value, "pod-"))
					return n, err == nil && n < pods
				}
			}
			return 0, false
		},
	}
}

// run decodes a body with a decoder that the test holds, so that what the decoder held can be read afterwards.
func run(t *testing.T, body string, request Request) (*decoder, []signals.Frame) {
	t.Helper()
	asked, refused := request.plan()
	require.Nil(t, refused)
	d := &decoder{
		scan: scanner{b: []byte(body), pos: 0, inexact: false}, request: &request, read: asked, resultAt: -1, dataAt: -1,
	}
	frames, refused := d.run()
	require.Nil(t, refused)
	return d, frames
}

// The decoder keeps the series that can become frames and no more, as it reads, whatever the order that they come in
// and however many there are: the worst order for it is the one in which each series sorts before the ones that it has.
func TestTheDecoderNeverHoldsMoreSeriesThanAResponseMay(t *testing.T) {
	const (
		pods   = 4
		series = 3000
	)
	var body strings.Builder
	body.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	for i := series - 1; i >= 0; i-- {
		if i < series-1 {
			body.WriteByte(',')
		}
		body.WriteString(`{"metric":{"pod":"pod-` + strconv.Itoa(i%pods) + `","container":"c` + strconv.Itoa(1_000_000+i) +
			`"},"values":[[1700000000,"1"]]}`)
	}
	body.WriteString(`]}}`)
	window := signals.ReadWindow{Range: &signals.Window{From: from, To: from, Step: stepSize}}

	d, frames := run(t, body.String(), podRequest(pods, window))

	m := &d.matrix
	require.LessOrEqual(t, m.peakSeries, pods*(signals.MaxSeriesPerSubject+1),
		"a subject holds its 64 series and the one that is added before another is let go")
	require.Equal(t, pods*signals.MaxSeriesPerSubject, m.retained, "and 64 are what is left")
	for subject := range m.recs {
		require.Len(t, m.recs[subject], signals.MaxSeriesPerSubject)
		require.Equal(t, series/pods, m.matched[subject], "while the series that match are all counted")
	}
	require.Len(t, frames, pods*signals.MaxSeriesPerSubject)
}

func TestTheDecoderHoldsNoSampleOfASeriesThatItDoesNotMakeAFrameOf(t *testing.T) {
	const slots = 3000
	var body strings.Builder
	body.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	for i := 0; i < 500; i++ {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`{"metric":{"pod":"pod-0","container":"c` + strconv.Itoa(1_000_000-i) +
			`"},"values":[[1700000000,"1"]]}`)
	}
	body.WriteString(`]}}`)
	window := signals.ReadWindow{Range: &signals.Window{From: from, To: from + (slots-1)*stepSize, Step: stepSize}}

	d, frames := run(t, body.String(), podRequest(1, window))

	m := &d.matrix
	require.LessOrEqual(t, m.peakSeries, signals.MaxSeriesPerSubject+1)
	require.LessOrEqual(t, cap(m.times), signals.MaxPoints, "the samples of a series are held for one series at a time")
	require.Len(t, frames, signals.MaxPoints/slots, "and the budget on rows is given to the first series that fit it")
}

// The samples of one series are held to what a frame holds, and the scratch that reads them does not grow past it.
func TestTheSamplesOfOneSeriesAreHeldToAFrame(t *testing.T) {
	var body strings.Builder
	body.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"pod-0"},"values":[`)
	for i := range 3 * signals.MaxPoints {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`[` + strconv.Itoa(1_700_000_000+i) + `,"1"]`)
	}
	body.WriteString(`]}]}}`)
	window := signals.ReadWindow{Range: &signals.Window{From: 1_700_000_000_000_000, To: 1_700_100_000_000_000}}

	d, frames := run(t, body.String(), podRequest(1, window))

	require.LessOrEqual(t, cap(d.matrix.times), signals.MaxPoints)
	require.LessOrEqual(t, cap(d.matrix.values), signals.MaxPoints)
	require.Equal(t, signals.MaxPoints, d.matrix.recs[0][0].rows)
	require.Equal(t, signals.MaxPoints, frames[0].Rows)
}
