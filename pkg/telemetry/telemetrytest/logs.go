package telemetrytest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// maxLogLine is the longest log line Entries parses.
const maxLogLine = 1 << 20

// LogCapture holds the JSON lines a logger wrote.
type LogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// CaptureLogs returns a slog logger that writes JSON at debug level into the
// returned LogCapture, which is the format the plugin log backend writes.
func CaptureLogs() (*slog.Logger, *LogCapture) {
	c := &LogCapture{}
	h := slog.NewJSONHandler(c, &slog.HandlerOptions{Level: slog.LevelDebug})
	return slog.New(h), c
}

// Write implements io.Writer. Use it as the output of any JSON logger, not
// only the one CaptureLogs builds.
func (c *LogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

// Entry is one parsed log line.
type Entry map[string]any

// Level returns the "level" field, or "" when it is missing.
func (e Entry) Level() string { s, _ := e["level"].(string); return s }

// Message returns the "msg" field, or "" when it is missing.
func (e Entry) Message() string { s, _ := e["msg"].(string); return s }

// Entries parses every captured line. A line that is not a JSON object is an
// error: it means the logger did not write JSON.
func (c *LogCapture) Entries() ([]Entry, error) {
	c.mu.Lock()
	data := bytes.Clone(c.buf.Bytes())
	c.mu.Unlock()
	var out []Entry
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, maxLogLine)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("line %d is not a JSON object: %w: %q", n, err, sc.Text())
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// String returns the raw captured text, for canary scans.
func (c *LogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// AssertJSON fails t when any captured line is not a JSON object, or lacks a
// level or message. It returns the parsed entries.
func (c *LogCapture) AssertJSON(t testing.TB) []Entry {
	t.Helper()
	es, err := c.Entries()
	if err != nil {
		t.Fatalf("telemetrytest: %v", err)
	}
	for i, e := range es {
		if e.Level() == "" || e.Message() == "" {
			t.Errorf("log line %d has no level or msg: %v", i+1, e)
		}
	}
	return es
}

// AssertLevels fails t unless the captured levels equal want, in order. A level
// is the string the handler writes: DEBUG, INFO, WARN or ERROR.
func (c *LogCapture) AssertLevels(t testing.TB, want ...string) {
	t.Helper()
	es := c.AssertJSON(t)
	got := make([]string, len(es))
	for i, e := range es {
		got[i] = e.Level()
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("log levels = %v, want %v", got, want)
	}
}

// AssertNoCanary fails t when a canary appears anywhere in the captured text.
func (c *LogCapture) AssertNoCanary(t testing.TB, canaries ...string) {
	t.Helper()
	text := c.String()
	for _, canary := range canaries {
		if canary == "" {
			t.Fatal("telemetrytest: empty canary matches everything")
		}
		if strings.Contains(text, canary) {
			t.Errorf("canary %q leaked into logs", canary)
		}
	}
}
