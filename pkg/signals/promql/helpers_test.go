package promql_test

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

const (
	testPlugin = "kubernetes"
	// start is 2023-11-14T22:13:20Z in microseconds, the instant of the recorded answers, and step is 15 s.
	start = int64(1_700_000_000_000_000)
	step  = int64(15_000_000)
)

// fixture reads a recorded answer.
func fixture(t testing.TB, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return body
}

// podSubject is the subject of the pod with the name given, in the connection prod.
func podSubject(name string) signals.QuerySubject {
	incarnation := "uid-" + name
	return signals.QuerySubject{PluginID: testPlugin, Subject: resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider:  "kubernetes",
				Authority: "auth-1",
				Type:      "core/v1/Pod",
				Scope:     []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
				ID:        name,
			},
			Incarnation: &incarnation,
		},
	}}
}

func podsOf(names ...string) []signals.QuerySubject {
	out := make([]signals.QuerySubject, len(names))
	for i, name := range names {
		out[i] = podSubject(name)
	}
	return out
}

// byPod maps a series to the subject whose pod name is the value of its pod label.
func byPod(names ...string) func([]signals.Label) (int, bool) {
	return func(labels []signals.Label) (int, bool) {
		for i := range labels {
			if labels[i].Key != "pod" {
				continue
			}
			for n, name := range names {
				if name == labels[i].Value {
					return n, true
				}
			}
		}
		return 0, false
	}
}

func currentAt(at int64, age time.Duration) signals.ReadWindow {
	return signals.ReadWindow{Current: &signals.CurrentRead{At: at, MaxSampleAge: age}}
}

func rangeOf(from, to, stepSize int64) signals.ReadWindow {
	return signals.ReadWindow{Range: &signals.Window{From: from, To: to, Step: stepSize}}
}

// requestFor makes the request for the pods named, and the window given.
func requestFor(window signals.ReadWindow, names ...string) promql.Request {
	return promql.Request{
		Source:   signals.Source{PluginID: testPlugin, ConnectionID: "prod", Native: true},
		Signal:   "pod.cpu",
		Unit:     unit.Cores,
		Window:   window,
		Subjects: podsOf(names...),
		Match:    byPod(names...),
	}
}

// decode decodes a body and requires that every frame is valid.
func decode(t testing.TB, body []byte, request promql.Request) []signals.Frame {
	t.Helper()
	frames, err := promql.Decode(body, request)
	require.NoError(t, err)
	for i := range frames {
		require.NoError(t, frames[i].Validate(nil), "frame %d", i)
	}
	return frames
}

// refusal decodes a body that must be refused, and returns the refusal.
func refusal(t testing.TB, body []byte, request promql.Request) *promql.Error {
	t.Helper()
	frames, err := promql.Decode(body, request)
	require.Nil(t, frames)
	var refused *promql.Error
	require.ErrorAs(t, err, &refused)
	return refused
}

// numbers lists the values of a number field, and "null" for a row with none.
func numbers(f *signals.Field, rows int) []string {
	out := make([]string, rows)
	for i := range out {
		if f.IsNull(i) {
			out[i] = "null"
		} else {
			out[i] = strconv.FormatFloat(f.Numbers[i], 'g', -1, 64)
		}
	}
	return out
}

// seriesValues lists the values of a series frame.
func seriesValues(f *signals.Frame) []string { return numbers(&f.Fields[1], f.Rows) }

// causes lists the causes that a frame was truncated for.
func causes(f *signals.Frame) []signals.Cause { return f.Meta.Truncated.Causes }

// labelMap lists the labels of the value field of a frame.
func labelMap(f *signals.Frame) map[string]string {
	out := make(map[string]string)
	for _, label := range f.Fields[1].Labels {
		out[label.Key] = label.Value
	}
	return out
}

// subjectName is the id of the resource that the one subject of a series frame names.
func subjectName(f *signals.Frame) string {
	return f.Meta.Subjects[0].Subject.Reference.Address.ID
}

// statuses lists the status of each row of a numeric frame.
func statuses(f *signals.Frame) []signals.Status {
	codes := f.Fields[2].Codes
	out := make([]signals.Status, len(codes))
	for i, code := range codes {
		out[i] = signals.StatusFromCode(int(code))
	}
	return out
}

// rowSubjects lists the id of the resource of each row of a numeric frame.
func rowSubjects(f *signals.Frame) []string {
	refs := f.Fields[0].Refs
	out := make([]string, len(refs))
	for i, n := range refs {
		out[i] = f.Meta.Subjects[n].Subject.Reference.Address.ID
	}
	return out
}

// isGap reports whether f is a number that no value stands for.
func isGap(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) }
