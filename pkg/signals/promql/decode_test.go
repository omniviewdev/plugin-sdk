package promql_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql"
)

func TestAVectorAnswersEveryAskedSubject(t *testing.T) {
	request := requestFor(currentAt(start, 0), "pod-a", "pod-b", "pod-c")
	frames := decode(t, fixture(t, "vector.json"), request)

	require.Len(t, frames, 1, "one numeric frame for the signal")
	f := &frames[0]
	require.Equal(t, signals.KindNumeric, f.Meta.Kind)
	require.Equal(t, signals.StatusOK, f.Meta.Status)
	require.Equal(t, request.Source, f.Meta.Source)
	require.Equal(t, 3, f.Rows)
	require.Equal(t, []string{"pod-a", "pod-b", "pod-c"}, rowSubjects(f),
		"a row for each asked subject, in the order asked")
	require.Equal(t, "pod.cpu", f.Fields[1].Name)
	require.Equal(t, request.Unit, f.Fields[1].Unit)
	require.Equal(t, []string{"0.25", "1", "null"}, numbers(&f.Fields[1], f.Rows))
	require.Equal(t, []signals.Status{signals.StatusOK, signals.StatusOK, signals.StatusMissing}, statuses(f),
		"a subject that no series maps to is missing, and a series that is not any subject's is left out")
	const sampleTime = start + 500_000
	require.Equal(t, sampleTime, f.Fields[3].Times[0], "the observed time is the sample's own")
	require.Equal(t, sampleTime, f.Fields[3].Times[1])
	require.True(t, f.Fields[3].IsNull(2), "a missing row has no observed time")
	require.False(t, f.Meta.Truncated.Truncated)
}

func TestAnEmptyVectorMakesEverySubjectMissing(t *testing.T) {
	body := []byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`)
	frames := decode(t, body, requestFor(currentAt(start, 0), "pod-a", "pod-b"))

	require.Len(t, frames, 1)
	require.Equal(t, []signals.Status{signals.StatusMissing, signals.StatusMissing}, statuses(&frames[0]))
	require.Equal(t, []string{"null", "null"}, numbers(&frames[0].Fields[1], 2), "a missing row holds no zero")
}

func TestASampleOlderThanTheMaxAgeIsMissing(t *testing.T) {
	// The recorded samples are at start + 0.5 s.
	at := start + int64(100*time.Second/time.Microsecond)
	frames := decode(t, fixture(t, "vector.json"), requestFor(currentAt(at, time.Minute), "pod-a", "pod-b"))

	require.Equal(t, []signals.Status{signals.StatusMissing, signals.StatusMissing}, statuses(&frames[0]))
	require.Equal(t, []string{"null", "null"}, numbers(&frames[0].Fields[1], 2))

	fresh := decode(t, fixture(t, "vector.json"), requestFor(currentAt(at, 2*time.Minute), "pod-a", "pod-b"))
	require.Equal(t, []signals.Status{signals.StatusOK, signals.StatusOK}, statuses(&fresh[0]),
		"the same samples are values when the source's own freshness allows them")
}

func TestAVectorWithTwoSeriesForOneSubjectIsAmbiguous(t *testing.T) {
	frames := decode(t, fixture(t, "vector_two_series.json"), requestFor(currentAt(start, 0), "pod-a", "pod-b"))

	f := &frames[0]
	require.Equal(t, []signals.Status{signals.StatusAmbiguous, signals.StatusOK}, statuses(f))
	require.Equal(t, []string{"null", "4"}, numbers(&f.Fields[1], f.Rows), "the two series of pod-a are not summed into 3")
}

func TestAMissingGridPointIsANull(t *testing.T) {
	to := start + 4*step
	frames := decode(t, fixture(t, "matrix_grid_gap.json"), requestFor(rangeOf(start, to, step), "pod-a"))

	require.Len(t, frames, 1)
	f := &frames[0]
	require.Equal(t, signals.KindSeries, f.Meta.Kind)
	require.Equal(t, 5, f.Rows, "a row for each slot of the grid, to the last slot")
	require.Equal(t, []string{"1", "2", "null", "4", "null"}, seriesValues(f))
	require.True(t, f.Fields[0].OnGrid(), "a series of a read with a step is on its grid")
	require.Equal(t, signals.Grid{From: start, Step: step}, f.Fields[0].Grid)
	require.Equal(t, &signals.Window{From: start, To: to, Step: step}, f.Meta.Window)
	require.NotNil(t, f.Meta.ObservedAt)
	require.Equal(t, start+3*step, *f.Meta.ObservedAt, "the series was observed when its last sample says")
	require.Equal(t, "pod-a", subjectName(f))
	require.Equal(t, map[string]string{"__name__": "pod_cpu", "pod": "pod-a"}, labelMap(f))
}

func TestAGridEndsAtTheLastSlotInsideTheRange(t *testing.T) {
	to := start + 4*step + step/2
	frames := decode(t, fixture(t, "matrix_grid_gap.json"), requestFor(rangeOf(start, to, step), "pod-a"))

	require.Equal(t, 5, frames[0].Rows)
	require.Equal(t, start+4*step, frames[0].Meta.Window.To)
}

func TestNaNInfAndStaleAreGaps(t *testing.T) {
	t.Run("a matrix", func(t *testing.T) {
		frames := decode(t, fixture(t, "matrix_gaps.json"), requestFor(rangeOf(start, start+4*step, step), "pod-a"))
		require.Equal(t, []string{"1", "null", "null", "null", "5"}, seriesValues(&frames[0]),
			"NaN, +Inf and -Inf are gaps, and not 0 and not a value")
	})
	t.Run("a vector", func(t *testing.T) {
		request := requestFor(currentAt(start, 0), "pod-a", "pod-b", "pod-c", "pod-d")
		frames := decode(t, fixture(t, "vector_gaps.json"), request)
		f := &frames[0]
		require.Equal(t, []string{"null", "null", "null", "0"}, numbers(&f.Fields[1], f.Rows),
			"a gap holds no value, and a zero that the source sent is still a zero")
		require.Equal(t,
			[]signals.Status{signals.StatusMissing, signals.StatusMissing, signals.StatusMissing, signals.StatusOK},
			statuses(f))
		require.Equal(t, start, f.Fields[3].Times[0], "a gap is still a sample, and is observed when it says")
	})
	t.Run("a value that is too large for a float is a gap", func(t *testing.T) {
		body := []byte(`{"status":"success","data":{"resultType":"matrix","result":[` +
			`{"metric":{"pod":"pod-a"},"values":[[1700000000,"1e999"],[1700000015,"-1e999"],[1700000030,"7"]]}]}}`)
		frames := decode(t, body, requestFor(rangeOf(start, start+2*step, step), "pod-a"))
		require.Equal(t, []string{"null", "null", "7"}, seriesValues(&frames[0]))
	})
}

func TestTheTimesOfAReadWithNoStepAreTheSources(t *testing.T) {
	from, to := start, start+60_000_000
	frames := decode(t, fixture(t, "matrix_own_times.json"), requestFor(rangeOf(from, to, 0), "pod-a"))

	f := &frames[0]
	require.False(t, f.Fields[0].OnGrid())
	require.Equal(t, []int64{start + 1_250_000, start + 7_500_000, start + 40_125_000}, f.Fields[0].Times,
		"the source's own times, to the microsecond, and nothing is resampled")
	require.Equal(t, []string{"1", "null", "3"}, seriesValues(f))
	require.Equal(t, &signals.Window{From: from, To: to, Step: 0}, f.Meta.Window)
}

func TestTwoSeriesOfOneSubjectAreNeverSummed(t *testing.T) {
	request := requestFor(rangeOf(start, start+step, step), "pod-a", "pod-b")
	frames := decode(t, fixture(t, "matrix_two_series.json"), request)

	require.Len(t, frames, 3, "a frame for each series of the subjects, and none for a series that is no subject's")
	require.Equal(t, "pod-a", subjectName(&frames[0]))
	require.Equal(t, "pod-a", subjectName(&frames[1]))
	require.Equal(t, "pod-b", subjectName(&frames[2]))
	require.Equal(t, "app", labelMap(&frames[0])["container"], "the series of a subject are in order of their labels")
	require.Equal(t, "sidecar", labelMap(&frames[1])["container"])
	require.Equal(t, []string{"1", "1"}, seriesValues(&frames[0]))
	require.Equal(t, []string{"2", "2"}, seriesValues(&frames[1]), "no value of pod-a is 3")
	require.Equal(t, []string{"4", "4"}, seriesValues(&frames[2]))
	for i := range frames {
		require.False(t, frames[i].Meta.Truncated.Truncated, "frame %d", i)
		require.Len(t, frames[i].Fields[1].Labels, 2, "the labels are kept")
	}
}

func TestSeriesOverTheCapAreDroppedAndSaid(t *testing.T) {
	const series = signals.MaxSeriesPerSubject + 1
	var body strings.Builder
	body.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	// The series are sent in the reverse of their label order, so that the cap is told from the order of arrival.
	for i := series - 1; i >= 0; i-- {
		body.WriteString(`{"metric":{"pod":"pod-a","container":"c` + pad2(i) + `"},"values":[[1700000000,"` +
			strconv.Itoa(i) + `"]]},`)
	}
	body.WriteString(`{"metric":{"pod":"pod-b"},"values":[[1700000000,"7"]]}]}}`)

	frames := decode(t, []byte(body.String()), requestFor(rangeOf(start, start, step), "pod-a", "pod-b"))

	require.Len(t, frames, signals.MaxSeriesPerSubject+1, "the 64 first series of pod-a, and the one of pod-b")
	for i := range signals.MaxSeriesPerSubject {
		f := &frames[i]
		require.Equal(t, "pod-a", subjectName(f))
		require.Equal(t, "c"+pad2(i), labelMap(f)["container"], "the first 64 by sorted label set are kept")
		require.Equal(t, []signals.Cause{signals.CauseBudget}, causes(f), "and each says that the cap left one out")
		require.True(t, f.Meta.Truncated.Truncated)
	}
	last := &frames[signals.MaxSeriesPerSubject]
	require.Equal(t, "pod-b", subjectName(last))
	require.False(t, last.Meta.Truncated.Truncated, "a subject under the cap is whole")
}

func TestAnAbsentSeriesIsAStatus(t *testing.T) {
	t.Run("one subject has no series", func(t *testing.T) {
		request := requestFor(rangeOf(start, start+step, step), "pod-a", "pod-b", "pod-c")
		frames := decode(t, fixture(t, "matrix_two_series.json"), request)

		require.Len(t, frames, 4)
		missing := &frames[3]
		require.Equal(t, signals.KindSeries, missing.Meta.Kind)
		require.Equal(t, signals.StatusMissing, missing.Meta.Status)
		require.Zero(t, missing.Rows)
		require.Empty(t, missing.Fields, "a frame of a status holds no data and no zero")
		require.NotEmpty(t, missing.Meta.Message)
		for i := range 3 {
			require.Equal(t, signals.StatusOK, frames[i].Meta.Status)
		}
	})
	t.Run("an empty answer", func(t *testing.T) {
		body := []byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`)
		frames := decode(t, body, requestFor(rangeOf(start, start+step, step), "pod-a"))
		require.Len(t, frames, 1)
		require.Equal(t, signals.StatusMissing, frames[0].Meta.Status)
	})
	t.Run("a series with no sample is no series", func(t *testing.T) {
		body := []byte(`{"status":"success","data":{"resultType":"matrix","result":[` +
			`{"metric":{"pod":"pod-a"},"values":[]}]}}`)
		frames := decode(t, body, requestFor(rangeOf(start, start+step, step), "pod-a"))
		require.Len(t, frames, 1)
		require.Equal(t, signals.StatusMissing, frames[0].Meta.Status)
	})
}

func TestAnErrorAnswerIsTyped(t *testing.T) {
	request := requestFor(currentAt(start, 0), "pod-a")
	tests := []struct {
		name string
		body []byte
		kind promql.ErrorKind
	}{
		{"a bad query", fixture(t, "error_bad_data.json"), promql.InvalidQuery},
		{"a timeout", fixture(t, "error_timeout.json"), promql.Unavailable},
		{"an error of a type that is not known", []byte(`{"status":"error","errorType":"surprise","error":"x"}`),
			promql.Unavailable},
		{"an error with no type", []byte(`{"status":"error","error":"x"}`), promql.Unavailable},
		{"the type after the data", []byte(`{"error":"x","status":"error","data":{"resultType":"vector","result":[]},` +
			`"errorType":"bad_data"}`), promql.InvalidQuery},
		{"an HTML page", []byte("<html>502 Bad Gateway</html>"), promql.Unavailable},
		{"nothing", nil, promql.Unavailable},
		{"a status that is not one", []byte(`{"status":"maybe","data":{"resultType":"vector","result":[]}}`),
			promql.Unavailable},
		{"no status", []byte(`{"data":{"resultType":"vector","result":[]}}`), promql.Unavailable},
		{"no data", []byte(`{"status":"success"}`), promql.Unavailable},
		{"no result", []byte(`{"status":"success","data":{"resultType":"vector"}}`), promql.Unavailable},
		{"text after the answer", []byte(`{"status":"success","data":{"resultType":"vector","result":[]}} x`),
			promql.Unavailable},
		{"a sample that is not a pair", []byte(`{"status":"success","data":{"resultType":"vector","result":[` +
			`{"metric":{"pod":"pod-a"},"value":[1700000000]}]}}`), promql.Unavailable},
		{"a value that is a number", []byte(`{"status":"success","data":{"resultType":"vector","result":[` +
			`{"metric":{"pod":"pod-a"},"value":[1700000000,1]}]}}`), promql.Unavailable},
		{"a time beyond what a frame holds", []byte(`{"status":"success","data":{"resultType":"vector","result":[` +
			`{"metric":{"pod":"pod-a"},"value":[99999999999,"1"]}]}}`), promql.Unavailable},
		{"a time with an exponent", []byte(`{"status":"success","data":{"resultType":"vector","result":[` +
			`{"metric":{"pod":"pod-a"},"value":[1.7e9,"1"]}]}}`), promql.Unavailable},
		{"a label that is repeated", []byte(`{"status":"success","data":{"resultType":"vector","result":[` +
			`{"metric":{"pod":"pod-a","pod":"pod-b"},"value":[1700000000,"1"]}]}}`), promql.Unavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refused := refusal(t, tt.body, request)
			require.Equal(t, tt.kind, refused.Kind)
			require.NotContains(t, refused.Error(), "secret-token-text", "no byte of the body is in the refusal")
			require.NotContains(t, refused.Error(), "parse error")
		})
	}
}

func TestAScalarAnswerIsRefused(t *testing.T) {
	current := requestFor(currentAt(start, 0), "pod-a")
	window := requestFor(rangeOf(start, start+step, step), "pod-a")
	tests := []struct {
		name    string
		body    []byte
		request promql.Request
	}{
		{"a scalar", fixture(t, "scalar.json"), current},
		{"a string", fixture(t, "string.json"), current},
		{"a native histogram", fixture(t, "histogram.json"), current},
		{"a native histogram in a matrix", []byte(`{"status":"success","data":{"resultType":"matrix","result":[` +
			`{"metric":{"pod":"pod-a"},"histograms":[[1700000000,{"count":"1"}]]}]}}`), window},
		{"a type that is not one", []byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`), current},
		{"a scalar after its result", []byte(`{"data":{"result":[1700000000,"3"],"resultType":"scalar"},` +
			`"status":"success"}`), current},
		{"a matrix for a current read", fixture(t, "matrix_grid_gap.json"), current},
		{"a vector for a range", fixture(t, "vector.json"), window},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, promql.InvalidResult, refusal(t, tt.body, tt.request).Kind)
		})
	}
}

func TestASampleThatIsNotOnTheGridIsRefused(t *testing.T) {
	request := requestFor(rangeOf(start, start+3*step, step), "pod-a")
	series := func(values string) []byte {
		return []byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"pod-a"},"values":[` +
			values + `]}]}}`)
	}
	tests := map[string][]byte{
		"between two slots": series(`[1700000000,"1"],[1700000007,"2"]`),
		"before the range":  series(`[1699999985,"1"]`),
		"after the range":   series(`[1700000060,"1"]`),
		"twice":             series(`[1700000015,"1"],[1700000015,"2"]`),
		"backwards":         series(`[1700000030,"1"],[1700000015,"2"]`),
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, promql.InvalidResult, refusal(t, body, request).Kind)
		})
	}

	own := requestFor(rangeOf(start, start+3*step, 0), "pod-a")
	for name, body := range map[string][]byte{
		"own times backwards":   series(`[1700000030,"1"],[1700000015,"2"]`),
		"own time out of range": series(`[1700000060,"1"]`),
		"own time before range": series(`[1699999999,"1"]`),
		"own time repeated":     series(`[1700000015,"1"],[1700000015,"1"]`),
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, promql.InvalidResult, refusal(t, body, own).Kind)
		})
	}
}

func TestLabelsKeepWhatAFrameMayHold(t *testing.T) {
	frames := decode(t, fixture(t, "matrix_labels.json"), requestFor(rangeOf(start, start, step), "pod-a"))

	f := &frames[0]
	require.Equal(t, map[string]string{
		"pod":   "pod-a",
		"quote": "say \"hi\"\\n",
		"uni":   "é😀",
		"bad":   "\uFFFDx",
	}, labelMap(f), "escapes are read, a lone surrogate is U+FFFD, and the keys a window refuses are left out")
	require.Equal(t, []signals.Cause{signals.CauseBytes}, causes(f), "and the frame says that it left labels out")
}

func TestATextThatIsNotUTF8IsRepairedAndSaid(t *testing.T) {
	body := []byte("{\"status\":\"success\",\"data\":{\"resultType\":\"matrix\",\"result\":[" +
		"{\"metric\":{\"pod\":\"pod-a\",\"bad\":\"a\xffb\xfe\",\"\xff\":\"k\",\"\xfe\":\"j\"}," +
		"\"values\":[[1700000000,\"1\"]]}]}}")

	frames := decode(t, body, requestFor(rangeOf(start, start, step), "pod-a"))

	f := &frames[0]
	require.Equal(t, map[string]string{"pod": "pod-a", "bad": "a\uFFFDb\uFFFD", "\uFFFD": "j"}, labelMap(f),
		"each run of bytes that is not UTF-8 is one U+FFFD, and of two keys that come to the same the first is kept")
	require.Equal(t, []signals.Cause{signals.CauseBytes, signals.CauseUTF8}, causes(f))
}

func TestLabelsOverTheCapsAreTrimmedAndSaid(t *testing.T) {
	var labels strings.Builder
	labels.WriteString(`"pod":"pod-a"`)
	for i := range signals.MaxLabels + 4 {
		labels.WriteString(`,"l` + pad2(i) + `":"v"`)
	}
	labels.WriteString(`,"long":"` + strings.Repeat("x", signals.MaxLabelValueBytes+1) + `"`)
	labels.WriteString(`,"` + strings.Repeat("k", signals.MaxLabelKeyBytes+1) + `":"v"`)
	body := []byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{` + labels.String() +
		`},"values":[[1700000000,"1"]]}]}}`)

	frames := decode(t, body, requestFor(rangeOf(start, start, step), "pod-a"))

	f := &frames[0]
	require.Len(t, f.Fields[1].Labels, signals.MaxLabels)
	require.Equal(t, "l00", f.Fields[1].Labels[0].Key, "the first by key are kept")
	require.Equal(t, []signals.Cause{signals.CauseBytes}, causes(f))
}

func TestTheOrderOfTheMembersOfTheAnswerDoesNotMatter(t *testing.T) {
	request := requestFor(rangeOf(start, start+step, step), "pod-a")
	got := decode(t, fixture(t, "matrix_result_first.json"), request)

	want := decode(t, []byte(`{"status":"success","data":{"resultType":"matrix","result":[`+
		`{"metric":{"pod":"pod-a"},"values":[[1700000000,"1"],[1700000015,"2"]]}]}}`), request)
	require.Len(t, want, 1)
	require.Equal(t, []string{"1", "2"}, seriesValues(&want[0]))
	require.Equal(t, want, got)
}

func TestARequestThatCannotBeWorkedFromIsRefused(t *testing.T) {
	body := fixture(t, "vector.json")
	good := requestFor(currentAt(start, 0), "pod-a")
	tests := map[string]func(*promql.Request){
		"no match function": func(r *promql.Request) { r.Match = nil },
		"no subject":        func(r *promql.Request) { r.Subjects = nil },
		"too many subjects": func(r *promql.Request) { r.Subjects = make([]signals.QuerySubject, signals.MaxSubjects+1) },
		"no read":           func(r *promql.Request) { r.Window = signals.ReadWindow{} },
		"two reads": func(r *promql.Request) {
			r.Window.Range = &signals.Window{From: start, To: start, Step: step}
		},
		"a read of rows": func(r *promql.Request) {
			r.Window = signals.ReadWindow{Rows: &signals.RowsRead{Limit: 1, Order: signals.OrderNewestFirst}}
		},
		"a range backwards":          func(r *promql.Request) { r.Window = rangeOf(start+1, start, step) },
		"a negative step":            func(r *promql.Request) { r.Window = rangeOf(start, start+step, -step) },
		"a grid over the cap":        func(r *promql.Request) { r.Window = rangeOf(0, step*signals.MaxPoints, step) },
		"a signal with no name":      func(r *promql.Request) { r.Signal = "" },
		"a unit that is not one":     func(r *promql.Request) { r.Unit = "furlongs" },
		"a subject that is not one":  func(r *promql.Request) { r.Subjects[0].PluginID = "" },
		"a subject out of the query": func(r *promql.Request) { r.Match = alwaysSubject(1) },
		"a subject below the query":  func(r *promql.Request) { r.Match = alwaysSubject(-1) },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			request := good
			request.Subjects = podsOf("pod-a")
			change(&request)
			require.Equal(t, promql.InvalidRequest, refusal(t, body, request).Kind)
		})
	}
}

func TestAnAnswerIsHeldToTheBudgetOfAResponse(t *testing.T) {
	// Two series of 6,000 slots each are 12,000 points, and a response holds 10,000.
	const slots = 6000
	var body strings.Builder
	body.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	body.WriteString(`{"metric":{"pod":"pod-a"},"values":[[1700000000,"1"]]},`)
	body.WriteString(`{"metric":{"pod":"pod-b"},"values":[[1700000000,"2"]]}]}}`)
	request := requestFor(rangeOf(start, start+(slots-1)*step, step), "pod-a", "pod-b")

	frames := decode(t, []byte(body.String()), request)

	require.Len(t, frames, 1, "the second series would take the response over its cap on points, and is left out")
	require.Equal(t, "pod-a", subjectName(&frames[0]))
	require.Equal(t, slots, frames[0].Rows)
	require.Equal(t, []signals.Cause{signals.CauseRows}, causes(&frames[0]), "and the frame that is kept says so")
}

func TestASeriesOverTheCapOnPointsIsCutAndSaid(t *testing.T) {
	var body strings.Builder
	body.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"pod-a"},"values":[`)
	for i := range signals.MaxPoints + 5 {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`[` + strconv.Itoa(1_700_000_000+i) + `,"1"]`)
	}
	body.WriteString(`]}]}}`)
	to := start + int64(signals.MaxPoints+5)*1_000_000

	frames := decode(t, []byte(body.String()), requestFor(rangeOf(start, to, 0), "pod-a"))

	require.Len(t, frames, 1)
	require.Equal(t, signals.MaxPoints, frames[0].Rows)
	require.Equal(t, []signals.Cause{signals.CauseRows}, causes(&frames[0]))
}

func TestMembersWeDoNotReadAreSkipped(t *testing.T) {
	body := []byte(`{"status":"success","extra":{"a":[1,2,{"b":null}],"c":true},"data":{"stats":{"x":"\"}"},` +
		`"resultType":"vector","result":[{"stat":[],"metric":{"pod":"pod-a"},"value":[1700000000,"3"],"more":false}]},` +
		`"warnings":["w"],"infos":[]}`)
	frames := decode(t, body, requestFor(currentAt(start, 0), "pod-a"))
	require.Equal(t, []string{"3"}, numbers(&frames[0].Fields[1], 1))
}

func TestWhitespaceBetweenTokensIsAllowed(t *testing.T) {
	body := []byte("{\n \"status\" : \"success\" ,\n \"data\" : {\n \"resultType\" : \"vector\" ,\n \"result\" : [ {\n" +
		" \"metric\" : { \"pod\" : \"pod-a\" } ,\n \"value\" : [ 1700000000 , \"3\" ] } ] } }\n")
	frames := decode(t, body, requestFor(currentAt(start, 0), "pod-a"))
	require.Equal(t, []string{"3"}, numbers(&frames[0].Fields[1], 1))
}

// alwaysSubject maps every series to the subject with the index given.
func alwaysSubject(i int) func([]signals.Label) (int, bool) {
	return func([]signals.Label) (int, bool) { return i, true }
}

func pad2(i int) string {
	if i < 10 {
		return "0" + strconv.Itoa(i)
	}
	return strconv.Itoa(i)
}
