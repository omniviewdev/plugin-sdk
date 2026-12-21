package promql_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql"
)

const matrixHead = `{"status":"success","data":{"resultType":"matrix","result":[`

// matrixOf makes the answer of a matrix from the series, which are JSON.
func matrixOf(series ...string) []byte {
	return []byte(matrixHead + strings.Join(series, ",") + `]}}`)
}

// seriesOf makes a series that has one sample, in the first slot, with the labels given as JSON members.
func seriesOf(labels string) string {
	return `{"metric":{` + labels + `},"values":[[1700000000,"1"]]}`
}

func TestARepeatedMemberIsRefused(t *testing.T) {
	const result = `"result":[{"metric":{"pod":"pod-a"},"values":[[1700000000,"1"]]}]`
	wrapped := func(data string) string { return `{"status":"success","data":{` + data + `}}` }
	tests := map[string]string{
		"data twice":                 `{"status":"success","data":{"resultType":"matrix",` + result + `},"data":{}}`,
		"data twice, result first":   `{"data":{` + result + `,"resultType":"matrix"},"data":{},"status":"success"}`,
		"data twice, status last":    `{"data":{},"data":{},"status":"success"}`,
		"status twice":               `{"status":"success","status":"success","data":{"resultType":"matrix",` + result + `}}`,
		"result type twice":          wrapped(`"resultType":"matrix","resultType":"matrix",` + result),
		"result twice":               `{"status":"success","data":{"resultType":"matrix",` + result + `,` + result + `}}`,
		"result twice, type last":    `{"status":"success","data":{` + result + `,` + result + `,"resultType":"matrix"}}`,
		"error type twice":           `{"errorType":"a","errorType":"b","status":"success","data":{}}`,
		"error twice":                `{"error":"a","error":"b","status":"success","data":{}}`,
		"data twice with null":       `{"status":"success","data":{},"data":null}`,
		"data after a late status":   `{"data":{"resultType":"matrix",` + result + `},"status":"success","data":{}}`,
		"the same data three times":  `{"data":{},"data":{},"data":{},"status":"success"}`,
		"status after repeated data": `{"data":{"resultType":"matrix",` + result + `},"data":{},"status":"success"}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			refused := refusal(t, []byte(body), requestFor(rangeOf(start, start, step), "pod-a"))
			require.Equal(t, promql.InvalidResult, refused.Kind)
		})
	}
}

// A repeated member is refused where it is met, so the work of a body does not grow with the members that it repeats.
// The result of the first answer comes before its type, which is the case that was read again for each repeat.
func TestARepeatedDataIsNotReadAgain(t *testing.T) {
	allocations := func(repeats int) float64 {
		body := `{"data":{"result":[{"metric":{"pod":"pod-a"},"values":[[1700000000,"1"],[1700000015,"2"]]}],` +
			`"resultType":"matrix"}` + strings.Repeat(`,"data":{}`, repeats) + `,"status":"success"}`
		request := requestFor(rangeOf(start, start+step, step), "pod-a")
		return testing.AllocsPerRun(5, func() {
			if _, err := promql.Decode([]byte(body), request); err == nil {
				t.Fatal("a repeated member was not refused")
			}
		})
	}
	require.InDelta(t, allocations(1), allocations(2000), 1, "the allocations of a decode do not grow with the repeats")
}

func TestAnErrorAnswerIsReadWhateverItsOrder(t *testing.T) {
	const data = `{"resultType":"matrix","result":[{"metric":{"pod":"pod-a"},"values":[[1700000000,"1"]]}]}`
	tests := []struct {
		name string
		body string
		kind promql.ErrorKind
	}{
		{"null data", `{"status":"error","data":null,"errorType":"bad_data"}`, promql.InvalidQuery},
		{"null data first", `{"data":null,"status":"error","errorType":"bad_data"}`, promql.InvalidQuery},
		{"the type first", `{"errorType":"bad_data","error":"x","status":"error"}`, promql.InvalidQuery},
		{"the type last", `{"status":"error","error":"x","data":null,"errorType":"bad_data"}`, promql.InvalidQuery},
		{"data that is not data", `{"data":"oops","status":"error","errorType":"bad_data"}`, promql.InvalidQuery},
		{"data that is a list", `{"data":[1,2,[3]],"errorType":"timeout","status":"error"}`, promql.Unavailable},
		{"data that is an answer", `{"data":` + data + `,"errorType":"bad_data","status":"error"}`, promql.InvalidQuery},
		{"data after the status", `{"status":"error","errorType":"bad_data","data":` + data + `}`, promql.InvalidQuery},
		{"data of a type that the read does not ask for", `{"status":"error","errorType":"bad_data","data":` +
			`{"resultType":"scalar","result":[1,"1"]}}`, promql.InvalidQuery},
		{"a type that is not known", `{"status":"error","errorType":"x","data":null}`, promql.Unavailable},
		{"no type", `{"status":"error","data":null}`, promql.Unavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refused := refusal(t, []byte(tt.body), requestFor(rangeOf(start, start, step), "pod-a"))
			require.Equal(t, tt.kind, refused.Kind)
			require.NotContains(t, refused.Error(), "oops", "no byte of the body is in the refusal")
		})
	}
	t.Run("an answer that succeeded and has no data", func(t *testing.T) {
		refused := refusal(t, []byte(`{"status":"success","data":null}`), requestFor(rangeOf(start, start, step), "pod-a"))
		require.Equal(t, promql.Unavailable, refused.Kind)
	})
	t.Run("data before the status of an answer that succeeded", func(t *testing.T) {
		frames := decode(t, []byte(`{"data":`+data+`,"status":"success"}`), requestFor(rangeOf(start, start, step), "pod-a"))
		require.Len(t, frames, 1)
		require.Equal(t, []string{"1"}, seriesValues(&frames[0]))
	})
}

func TestATimeThatCannotBeHeldExactlyIsRefused(t *testing.T) {
	grid := requestFor(rangeOf(start, start+step, step), "pod-a")
	own := requestFor(rangeOf(start, start+step, 0), "pod-a")
	current := requestFor(currentAt(start, 0), "pod-a")
	matrix := func(at string) []byte {
		return matrixOf(`{"metric":{"pod":"pod-a"},"values":[[` + at + `,"1"]]}`)
	}
	vector := func(at string) []byte {
		return []byte(`{"status":"success","data":{"resultType":"vector","result":[` +
			`{"metric":{"pod":"pod-a"},"value":[` + at + `,"1"]}]}}`)
	}
	for _, at := range []string{
		"1700000000.0000009", "1700000000.0000001", "1700000000.1234567", "1700000000.0000000001",
	} {
		t.Run(at, func(t *testing.T) {
			require.Equal(t, promql.InvalidResult, refusal(t, matrix(at), grid).Kind,
				"it would be taken for the slot at 1700000000, and it is not")
			require.Equal(t, promql.InvalidResult, refusal(t, matrix(at), own).Kind)
			require.Equal(t, promql.InvalidResult, refusal(t, vector(at), current).Kind)
		})
	}
	t.Run("places that are zero are exact", func(t *testing.T) {
		frames := decode(t, matrix("1700000000.0000000"), grid)
		require.Equal(t, []string{"1", "null"}, seriesValues(&frames[0]))
		frames = decode(t, matrix("1700000015.000000000"), grid)
		require.Equal(t, []string{"null", "1"}, seriesValues(&frames[0]))
		frames = decode(t, matrix("1700000000.123456"), own)
		require.Equal(t, []int64{start + 123_456}, frames[0].Fields[0].Times)
	})
}

func TestABodyOverTheCapIsRefusedAtTheDoor(t *testing.T) {
	request := requestFor(rangeOf(start, start+step, step), "pod-a")
	answer := string(matrixOf(seriesOf(`"pod":"pod-a"`)))

	atTheCap := []byte(answer + strings.Repeat(" ", signals.MaxResponseBytes-len(answer)))
	frames := decode(t, atTheCap, request)
	require.Len(t, frames, 1, "a body of as many bytes as a response may hold is read")

	over := slices.Concat(atTheCap, []byte(" "))
	refused := refusal(t, over, request)
	require.Equal(t, promql.InvalidResult, refused.Kind)

	reads := testing.AllocsPerRun(3, func() {
		if _, err := promql.Decode(over, request); err == nil {
			t.Fatal("a body over the cap was read")
		}
	})
	require.LessOrEqual(t, reads, 2.0, "and nothing is made for it")
}

func TestASeriesWhoseLabelsAFrameMayNotHoldIsRefused(t *testing.T) {
	label := func(key, value string) string { return `"` + key + `":"` + value + `"` }
	many := func(count int) string {
		parts := []string{label("pod", "pod-a")}
		for i := 1; i < count; i++ {
			parts = append(parts, label("l"+pad2(i), "v"))
		}
		return strings.Join(parts, ",")
	}
	escaped := func(n int) string { return strings.Repeat(`\u0041`, n) }
	over := []struct {
		name   string
		labels string
	}{
		{"one label over the count", many(signals.MaxLabels + 1)},
		{"a hundred labels", many(100)},
		{"a key over its cap", label("pod", "pod-a") + "," + label(strings.Repeat("k", signals.MaxLabelKeyBytes+1), "v")},
		{"a value over its cap", label("pod", "pod-a") + "," + label("v", strings.Repeat("x", signals.MaxLabelValueBytes+1))},
		{"a value that is over its cap once it is read", label("pod", "pod-a") + "," +
			label("v", escaped(signals.MaxLabelValueBytes+1))},
		{"a key that is over its cap once it is read", label("pod", "pod-a") + "," +
			label(escaped(signals.MaxLabelKeyBytes+1), "v")},
		{"a value that is over its length in the body", label("pod", "pod-a") + "," +
			label("v", strings.Repeat("x", 7*signals.MaxLabelValueBytes))},
		{"a key that is repeated", label("pod", "pod-a") + "," + label("x", "1") + "," + label("x", "2")},
		{"two keys that are one once they are repaired", label("pod", "pod-a") + ",\"\xff\":\"1\",\"\xfe\":\"2\""},
	}
	for _, tt := range over {
		t.Run(tt.name, func(t *testing.T) {
			var matched int
			counting := func(request promql.Request) promql.Request {
				inner := request.Match
				request.Match = func(labels []signals.Label) (int, bool) {
					matched += len(labels)
					return inner(labels)
				}
				return request
			}
			frames := decode(t, matrixOf(seriesOf(tt.labels)), counting(requestFor(rangeOf(start, start, step), "pod-a")))
			require.Len(t, frames, 1)
			require.Equal(t, signals.StatusMissing, frames[0].Meta.Status, "the series is not any subject's")
			require.Equal(t, []signals.Cause{signals.CauseBytes}, causes(&frames[0]), "and the answer says that it left one out")
			require.Zero(t, matched, "no label of it was matched, and none was matched cut short")

			vector := []byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{` + tt.labels +
				`},"value":[1700000000,"1"]}]}}`)
			matched = 0
			frames = decode(t, vector, counting(requestFor(currentAt(start, 0), "pod-a")))
			require.Equal(t, []signals.Status{signals.StatusMissing}, statuses(&frames[0]))
			require.Equal(t, []signals.Cause{signals.CauseBytes}, causes(&frames[0]))
			require.Zero(t, matched)
		})
	}

	t.Run("labels at the caps are kept", func(t *testing.T) {
		longest := label(strings.Repeat("k", signals.MaxLabelKeyBytes), escaped(signals.MaxLabelValueBytes))
		labels := many(signals.MaxLabels-1) + "," + longest
		frames := decode(t, matrixOf(seriesOf(labels)), requestFor(rangeOf(start, start, step), "pod-a"))
		require.Len(t, frames[0].Fields[1].Labels, signals.MaxLabels)
		require.False(t, frames[0].Meta.Truncated.Truncated)
	})
}

func TestTheLabelsOfAVectorAreRepairedAndSaid(t *testing.T) {
	body := []byte("{\"status\":\"success\",\"data\":{\"resultType\":\"vector\",\"result\":[" +
		"{\"metric\":{\"pod\":\"pod-a\",\"x\":\"a\xffb\"},\"value\":[1700000000,\"1\"]}]}}")
	var seen []signals.Label
	request := requestFor(currentAt(start, 0), "pod-a")
	inner := request.Match
	request.Match = func(labels []signals.Label) (int, bool) {
		seen = append([]signals.Label(nil), labels...)
		return inner(labels)
	}

	frames := decode(t, body, request)

	require.Equal(t, []signals.Label{{Key: "pod", Value: "pod-a"}, {Key: "x", Value: "a\uFFFDb"}}, seen,
		"a series is matched on the text that a frame holds, and not on bytes that are not text")
	require.Equal(t, []signals.Cause{signals.CauseUTF8}, causes(&frames[0]))
	require.Equal(t, []signals.Status{signals.StatusOK}, statuses(&frames[0]))
}

// The frames that are kept are the first by subject and sorted labels, whatever the order that the series come in.
func TestTheSeriesThatAreKeptDoNotDependOnTheirOrder(t *testing.T) {
	const slots = 4000 // Two series fit a response of 10,000 points, and three do not.
	series := map[string]string{}
	for _, name := range []string{"a1", "b1", "b2", "c1", "c2"} {
		series[name] = seriesOf(`"pod":"pod-` + name[:1] + `","container":"` + name + `"`)
	}
	request := requestFor(rangeOf(start, start+(slots-1)*step, step), "pod-a", "pod-b", "pod-c")
	orders := [][]string{
		{"c1", "b1", "a1", "b2", "c2"},
		{"a1", "b1", "b2", "c1", "c2"},
		{"c2", "c1", "b2", "b1", "a1"},
		{"b2", "c2", "a1", "c1", "b1"},
	}
	var first []signals.Frame
	for _, order := range orders {
		ordered := make([]string, len(order))
		for i, name := range order {
			ordered[i] = series[name]
		}
		frames := decode(t, matrixOf(ordered...), request)
		require.Len(t, frames, 2, "the first two by subject and labels, which are %v", order)
		require.Equal(t, "a1", labelMap(&frames[0])["container"])
		require.Equal(t, "b1", labelMap(&frames[1])["container"])
		for i := range frames {
			require.Equal(t, []signals.Cause{signals.CauseRows}, causes(&frames[i]))
		}
		if first == nil {
			first = frames
		}
		require.Equal(t, first, frames, "the frames are the same for every order of arrival, %v", order)
	}
}

// A response is held to signals.MaxResponseBytes with the frame that says a subject is missing, so a decode that
// fills the cap still passes the check of the whole response.
func TestAnAnswerAtTheCapOnBytesStillFitsAResponse(t *testing.T) {
	const (
		subjects = signals.MaxSubjects - 1
		perPod   = 39
	)
	names := make([]string, subjects+1)
	for i := range names {
		names[i] = "pod-" + strconv.Itoa(i)
	}
	series := make([]string, 0, subjects*perPod)
	padding := strings.Repeat("x", 250)
	for i := range subjects {
		for j := range perPod {
			series = append(series, seriesOf(`"pod":"`+names[i]+`","container":"c`+pad2(j)+padding+`"`))
		}
	}
	body := matrixOf(series...)
	require.LessOrEqual(t, len(body), signals.MaxResponseBytes, "the body itself is within the cap")
	request := requestFor(rangeOf(start, start, step), names...)

	frames := decode(t, body, request)

	last := &frames[len(frames)-1]
	require.Equal(t, signals.StatusMissing, last.Meta.Status, "the subject that has no series is said, after the series")
	response := signals.QueryResponse{Frames: frames}
	require.NoError(t, response.Validate(), "the frames of the answer are a valid response")
	size := 0
	for i := range frames {
		size += frames[i].Size()
		require.Contains(t, causes(&frames[i]), signals.CauseBytes, "every frame says that the cap left series out")
	}
	require.LessOrEqual(t, size, signals.MaxResponseBytes)
	require.Less(t, signals.MaxResponseBytes-size, 4096, "and the answer is cut where the cap is, and not far before it")
	require.Less(t, len(frames), subjects*perPod, "some series were left out")
}
