package telemetrytest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// UpdateEnv is the environment variable that makes golden assertions rewrite
// their file instead of comparing.
const UpdateEnv = "TELEMETRYTEST_UPDATE"

const (
	dirMode  = 0o750
	fileMode = 0o600
)

// SpanEntry is one distinct span in an inventory. Spans with the same name,
// parent name and attribute keys merge into one entry.
type SpanEntry struct {
	Name string `json:"name"`
	// Parent is the name of the parent span, "" for a root, or "(remote)" when
	// the parent is not in the recorded set.
	Parent string `json:"parent"`
	// Keys are the attribute keys the span carried, sorted. Values are not
	// recorded, so the golden file never holds data.
	Keys []string `json:"keys"`
	// Events are the span event names, sorted.
	Events []string `json:"events,omitempty"`
}

// MetricEntry is one metric in an inventory.
type MetricEntry struct {
	Name string `json:"name"`
	// Kind is counter, updown_counter, gauge, histogram or exponential_histogram.
	Kind string   `json:"kind"`
	Unit string   `json:"unit"`
	Keys []string `json:"keys"`
}

// Inventory is the shape of recorded telemetry: names, keys and parentage.
type Inventory struct {
	Spans   []SpanEntry   `json:"spans"`
	Metrics []MetricEntry `json:"metrics,omitempty"`
}

// SpanInventory builds the span part of an inventory, sorted and de-duplicated.
func SpanInventory(spans []sdktrace.ReadOnlySpan) []SpanEntry {
	names := make(map[[8]byte]string, len(spans))
	for _, s := range spans {
		names[s.SpanContext().SpanID()] = s.Name()
	}
	seen := map[string]bool{}
	out := []SpanEntry{}
	for _, s := range spans {
		e := SpanEntry{Name: s.Name(), Keys: []string{}}
		if p := s.Parent(); p.SpanID().IsValid() {
			e.Parent = "(remote)"
			if n, ok := names[p.SpanID()]; ok {
				e.Parent = n
			}
		}
		for _, kv := range s.Attributes() {
			e.Keys = append(e.Keys, string(kv.Key))
		}
		sort.Strings(e.Keys)
		for _, ev := range s.Events() {
			e.Events = append(e.Events, ev.Name)
		}
		sort.Strings(e.Events)
		e.Events = uniq(e.Events)
		e.Keys = uniq(e.Keys)
		id, _ := json.Marshal(e)
		if seen[string(id)] {
			continue
		}
		seen[string(id)] = true
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Parent != b.Parent {
			return a.Parent < b.Parent
		}
		return less(a.Keys, b.Keys)
	})
	return out
}

// MetricInventory builds the metric part of an inventory, sorted by name.
func MetricInventory(rm metricdata.ResourceMetrics) []MetricEntry {
	byName := map[string]*MetricEntry{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			e := byName[m.Name]
			if e == nil {
				e = &MetricEntry{Name: m.Name, Unit: m.Unit, Keys: []string{}}
				byName[m.Name] = e
			}
			var keys []string
			e.Kind, keys = describeData(m.Data)
			e.Keys = uniq(append(e.Keys, keys...))
			sort.Strings(e.Keys)
		}
	}
	out := make([]MetricEntry, 0, len(byName))
	for _, e := range byName {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func describeData(data metricdata.Aggregation) (string, []string) {
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		return sumInstrument(d.IsMonotonic), keysOf(sumSets(d.DataPoints))
	case metricdata.Sum[float64]:
		return sumInstrument(d.IsMonotonic), keysOf(sumSets(d.DataPoints))
	case metricdata.Gauge[int64]:
		return "gauge", keysOf(sumSets(d.DataPoints))
	case metricdata.Gauge[float64]:
		return "gauge", keysOf(sumSets(d.DataPoints))
	case metricdata.Histogram[int64]:
		return "histogram", keysOf(histSets(d.DataPoints))
	case metricdata.Histogram[float64]:
		return "histogram", keysOf(histSets(d.DataPoints))
	case metricdata.ExponentialHistogram[int64]:
		return "exponential_histogram", keysOf(expSets(d.DataPoints))
	case metricdata.ExponentialHistogram[float64]:
		return "exponential_histogram", keysOf(expSets(d.DataPoints))
	}
	return "", nil
}

func uniq(in []string) []string {
	if len(in) == 0 {
		return in
	}
	sort.Strings(in)
	out := in[:1]
	for _, s := range in[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

func less(a, b []string) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

// Marshal renders inv as the golden file format: indented JSON with a
// trailing newline.
func (inv Inventory) Marshal() []byte {
	b, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		panic(err) // Inventory holds only strings; marshal cannot fail.
	}
	return append(b, '\n')
}

// AssertGolden compares inv with the file at path. With TELEMETRYTEST_UPDATE=1
// it writes the file instead. A missing file fails the test and says how to
// create it.
func AssertGolden(t testing.TB, inv Inventory, path string) {
	t.Helper()
	got := inv.Marshal()
	if os.Getenv(UpdateEnv) == "1" {
		if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
			t.Fatalf("telemetrytest: %v", err)
		}
		if err := os.WriteFile(path, got, fileMode); err != nil {
			t.Fatalf("telemetrytest: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("telemetrytest: read golden %s: %v (run with %s=1 to create it)", path, err, UpdateEnv)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("inventory differs from %s (run with %s=1 to accept):\n%s",
			path, UpdateEnv, diffLines(string(want), string(got)))
	}
}

func keysOf(sets []attribute.Set) []string {
	var keys []string
	for _, set := range sets {
		for _, kv := range set.ToSlice() {
			keys = append(keys, string(kv.Key))
		}
	}
	return keys
}

// diffLines returns a short line diff: lines only in want are marked "-",
// lines only in got are marked "+".
func diffLines(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	inW, inG := map[string]int{}, map[string]int{}
	for _, l := range w {
		inW[l]++
	}
	for _, l := range g {
		inG[l]++
	}
	var b strings.Builder
	for _, l := range w {
		if inG[l] > 0 {
			inG[l]--
			continue
		}
		b.WriteString("- " + l + "\n")
	}
	for _, l := range g {
		if inW[l] > 0 {
			inW[l]--
			continue
		}
		b.WriteString("+ " + l + "\n")
	}
	return b.String()
}
