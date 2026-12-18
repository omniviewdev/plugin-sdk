package crash_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/crash"
)

const fakeFatal = "goroutine 7 [running]:\nruntime.throw({0x1, 0x2})\n\t/go/src/runtime/panic.go:1 +0x1\n" +
	"main.f()\n\t/home/u/x/main.go:5 +0x1\n"

func TestTailRingKeepsLastBytes(t *testing.T) {
	r := crash.NewTailRing(8)
	_, _ = r.Write([]byte("abc"))
	if got := string(r.Bytes()); got != "abc" {
		t.Fatalf("partial %q", got)
	}
	_, _ = r.Write([]byte("defgh"))
	if got := string(r.Bytes()); got != "abcdefgh" {
		t.Fatalf("exactly full %q", got)
	}
	_, _ = r.Write([]byte("ij"))
	if got := string(r.Bytes()); got != "cdefghij" {
		t.Fatalf("wrapped %q", got)
	}
	_, _ = r.Write([]byte("0123456789ABCDEF"))
	if got := string(r.Bytes()); got != "89ABCDEF" {
		t.Fatalf("oversize write %q", got)
	}
	_, _ = r.Write([]byte("xyz"))
	if got := string(r.Bytes()); got != "BCDEFxyz" {
		t.Fatalf("after oversize %q", got)
	}
}

func TestRunMonitorTee(t *testing.T) {
	dir := t.TempDir()
	var orig bytes.Buffer
	// No crash text: the tee still copies, but no files are written.
	err := crash.RunMonitorTee(strings.NewReader(""), strings.NewReader("hello\n"), &orig, dir, "s1", time.Second)
	if err != nil || orig.String() != "hello\n" {
		t.Fatalf("%v %q", err, orig.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files without crash text: %v", entries)
	}
	// Crash text: both files, stderr holds only the last StderrTailBytes.
	orig.Reset()
	big := strings.Repeat("x", crash.StderrTailBytes) + "fatal error: boom\n"
	err = crash.RunMonitorTee(strings.NewReader(fakeFatal), strings.NewReader(big), &orig, dir, "s1", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if orig.String() != big {
		t.Error("tee did not copy every byte")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "s1"+crash.ExtStderr))
	if len(b) != crash.StderrTailBytes || !strings.HasSuffix(string(b), "fatal error: boom\n") {
		t.Errorf("stderr file: %d bytes", len(b))
	}
	if c, _ := os.ReadFile(filepath.Join(dir, "s1"+crash.ExtCrash)); string(c) != fakeFatal {
		t.Errorf("crash file %q", c)
	}
}

func TestCollectAttachesStderrTail(t *testing.T) {
	dir := t.TempDir()
	writeFakeSession(t, dir, "f1", capsNow(), 1, fakeFatal)
	stderr := filepath.Join(dir, "f1"+crash.ExtStderr)
	writeFile(t, stderr, []byte("noise\nfatal error: concurrent map writes\n\ngoroutine 1 [running]:\n"))
	reps, err := crash.Collect(dir, capsOptions())
	if err != nil || len(reps) != 1 {
		t.Fatalf("%v %d", err, len(reps))
	}
	if reps[0].Kind != crash.KindFatal || reps[0].Message != "concurrent map writes" {
		t.Errorf("kind %s message %q", reps[0].Kind, reps[0].Message)
	}
	if err = crash.Remove(dir, "f1"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(stderr); !os.IsNotExist(err) {
		t.Error("Remove left the stderr file")
	}
}

func TestStderrFileCountsInCapsAndIsEvicted(t *testing.T) {
	dir := t.TempDir()
	for i, id := range []string{"old", "new"} {
		writeFakeSession(t, dir, id, capsNow().Add(time.Duration(i-2)*time.Minute), 1, fakeFatal)
		writeFile(t, filepath.Join(dir, id+crash.ExtStderr), bytes.Repeat([]byte("e"), 4000))
	}
	o := capsOptions()
	// One session is about 4 KB of stderr plus its small crash text and sidecar:
	// the cap fits one session only if the stderr bytes are counted.
	o.MaxBytes = 6000
	reps, _ := crash.Collect(dir, o)
	if len(reps) != 1 || reps[0].SessionID != "new" {
		t.Fatalf("got %d reports", len(reps))
	}
	if _, err := os.Stat(filepath.Join(dir, "old"+crash.ExtStderr)); !os.IsNotExist(err) {
		t.Error("eviction left the stderr file")
	}
	// A clean session leaves no stderr file behind either.
	writeFile(t, filepath.Join(dir, "clean"+crash.ExtStderr), []byte("x"))
	_, _ = crash.Collect(dir, o)
	if _, err := os.Stat(filepath.Join(dir, "clean"+crash.ExtStderr)); !os.IsNotExist(err) {
		t.Error("clean-session cleanup left the stderr file")
	}
}

func TestTeeFatalFillsMessageFromStderrTail(t *testing.T) {
	r := runHelper(t, helpers.v1, "tee-fatal-map")
	if r.exit != 2 || !strings.Contains(r.stderr, "concurrent map writes") {
		t.Fatalf("exit %d stderr:\n%.300s", r.exit, r.stderr)
	}
	rep := collectOne(t, r)
	if rep.Kind != crash.KindFatal || rep.Message != "concurrent map writes" {
		t.Errorf("kind %s message %q", rep.Kind, rep.Message)
	}
	if _, err := os.Stat(filepath.Join(r.dir, r.session+crash.ExtStderr)); err != nil {
		t.Errorf("stderr file: %v", err)
	}
}

func TestTeeMonitorKilledFallsBackToFileMode(t *testing.T) {
	r := runHelper(t, helpers.v1, "tee-kill-monitor")
	if r.exit != 2 {
		t.Fatalf("exit %d stderr:\n%.300s", r.exit, r.stderr)
	}
	if !strings.Contains(r.stderr, "still alive after monitor died") {
		t.Errorf("stderr lost after the monitor died:\n%.300s", r.stderr)
	}
	rep := collectOne(t, r)
	if rep.Kind != crash.KindPanic || !strings.Contains(rep.Message, "failed to load") {
		t.Errorf("report %s %q", rep.Kind, rep.Message)
	}
	if _, err := os.Stat(filepath.Join(r.dir, r.session+crash.ExtStderr)); !os.IsNotExist(err) {
		t.Error("file mode wrote a stderr file")
	}
}

func TestTeeCleanRunRestoresStderr(t *testing.T) {
	r := runHelper(t, helpers.v1, "tee-clean")
	if r.exit != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stderr)
	}
	if reps, _ := crash.Collect(r.dir, crash.CollectOptions{}); len(reps) != 0 {
		t.Errorf("clean tee run produced %d reports", len(reps))
	}
	if entries, _ := os.ReadDir(r.dir); len(entries) != 0 {
		t.Errorf("clean tee run left files: %v", entries)
	}
}
