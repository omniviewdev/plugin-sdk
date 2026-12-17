package crash_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/crash"
)

// Helper binaries built once in TestMain:
//   - helperV1: the crashhelper fixture, compiled with its source paths
//     rewritten under /home/alice/src/telemetry-kit (so raw crash text contains
//     a home directory to scrub, as a real user's build would)
//   - helperV2: the same program with every line shifted (an overlay adds
//     comment lines), to prove fingerprints ignore line numbers.
//
//nolint:gochecknoglobals // built once in TestMain (go build is slow) and shared by the tests.
var helpers struct {
	v1, v2 string
}

const fakeHome = "/home/alice/src/telemetry-kit"

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "crashhelper-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// A helper that does not build must fail the suite: skipping would let
	// CI pass without the subprocess crash tests.
	if err = buildHelpers(tmp); err != nil {
		fmt.Fprintln(os.Stderr, "crash tests:", err)
		_ = os.RemoveAll(tmp)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

func buildHelpers(tmp string) error {
	// go test puts its own go command first on PATH.
	goBin, err := exec.LookPath("go")
	if err != nil {
		return err
	}
	root, err := filepath.Abs("..")
	if err != nil {
		return err
	}
	src := filepath.Join(root, "crash", "internal", "crashhelper", "main.go")
	orig, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	padding := "package main\n\n" + strings.Repeat("// padding\n", 7)
	shifted := bytes.Replace(orig, []byte("package main\n"), []byte(padding), 1)
	shiftedPath := filepath.Join(tmp, "main_shifted.go")
	if err = os.WriteFile(shiftedPath, shifted, 0o600); err != nil {
		return err
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {src: shiftedPath}})
	if err != nil {
		return err
	}
	overlayPath := filepath.Join(tmp, "overlay.json")
	if err = os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		return err
	}
	gcflags := "-gcflags=-trimpath=" + root + "=>" + fakeHome
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	helpers.v1 = filepath.Join(tmp, "helper1"+exe)
	helpers.v2 = filepath.Join(tmp, "helper2"+exe)
	for _, b := range []struct {
		out   string
		extra []string
	}{{helpers.v1, nil}, {helpers.v2, []string{"-overlay=" + overlayPath}}} {
		args := append([]string{"build", gcflags, "-o", b.out}, b.extra...)
		args = append(args, "./internal/crashhelper")
		cmd := exec.CommandContext(context.Background(), goBin, args...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			return fmt.Errorf("build helper: %w\n%s", buildErr, out)
		}
	}
	return nil
}

const (
	helperTimeout  = 60 * time.Second
	collectTimeout = 10 * time.Second
	collectPoll    = 50 * time.Millisecond
	exitPanic      = 2 // the Go runtime's exit code for a crash
)

type runResult struct {
	dir     string
	session string
	exit    int
	stderr  string
}

func runHelper(t *testing.T, bin, mode string, env ...string) runResult {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), bin, dir, mode)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(helperTimeout):
		_ = cmd.Process.Kill()
		t.Fatalf("helper %s timed out", mode)
	}
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return runResult{
		dir:     dir,
		session: strings.TrimSpace(stdout.String()),
		exit:    code,
		stderr:  stderr.String(),
	}
}

// collectOne collects from r.dir, waiting briefly for a monitor child to
// finish writing, and requires exactly one report.
func collectOne(t *testing.T, r runResult) *crash.Report {
	t.Helper()
	deadline := time.Now().Add(collectTimeout)
	for {
		reps, err := crash.Collect(r.dir, crash.CollectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(reps) == 1 && (reps[0].Kind != crash.KindUncleanExit || time.Now().After(deadline)) {
			if reps[0].SessionID != r.session {
				t.Fatalf("session %s, want %s", reps[0].SessionID, r.session)
			}
			return reps[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %d reports", len(reps))
		}
		time.Sleep(collectPoll)
	}
}

func assertNoSecrets(t *testing.T, where, s string) {
	t.Helper()
	for _, bad := range []string{"alice", "123456789012", "example.com", "/mnt/project-files"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s leaks %q:\n%s", where, bad, s)
		}
	}
}

func TestPanicInGoroutine(t *testing.T) {
	r1 := runHelper(t, helpers.v1, "panic-goroutine")
	if r1.exit != exitPanic {
		t.Fatalf("exit %d, stderr:\n%s", r1.exit, r1.stderr)
	}
	rep := collectOne(t, r1)
	if rep.Kind != crash.KindPanic || rep.ExitClass != "panic" {
		t.Errorf("kind %s/%s", rep.Kind, rep.ExitClass)
	}
	wantMsg := "failed to load /home/<user>/.kube/config for <email> (context <eks-cluster>)"
	if rep.Message != wantMsg {
		t.Errorf("message %q\nwant    %q", rep.Message, wantMsg)
	}
	if rep.Service != "omniview.plugin.crashhelper" || rep.PluginID != "crashhelper" ||
		rep.AppVersion != "1.2.3-test" || rep.OS != runtime.GOOS || rep.CPUClass == "" {
		t.Errorf("metadata %+v", rep)
	}
	checkPanicFrames(t, rep)
	if !strings.Contains(rep.RawScrubbed, "/home/<user>/src/telemetry-kit/crash/internal/crashhelper/main.go") {
		t.Errorf("raw text not scrubbed as expected:\n%s", rep.RawScrubbed)
	}
	js, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecrets(t, "report JSON", string(js))
	assertNoSecrets(t, "preview", rep.Preview())
	if strings.Contains(string(js), r1.dir) {
		t.Error("RawPath serialised")
	}
	if !strings.Contains(r1.stderr, "/home/alice/.kube/config") {
		t.Error("sanity: raw stderr should contain the unscrubbed message")
	}

	// Same crash again: same fingerprint. Shifted lines: same fingerprint, different lines.
	rep2 := collectOne(t, runHelper(t, helpers.v1, "panic-goroutine"))
	rep3 := collectOne(t, runHelper(t, helpers.v2, "panic-goroutine"))
	if rep.Fingerprint != rep2.Fingerprint || rep.Fingerprint != rep3.Fingerprint {
		t.Errorf("fingerprints differ: %s %s %s", rep.Fingerprint, rep2.Fingerprint, rep3.Fingerprint)
	}
	if rep3.Crashed.Frames[0].Line == rep.Crashed.Frames[0].Line {
		t.Errorf("v2 should have shifted lines (both %d)", rep.Crashed.Frames[0].Line)
	}
	want := []string{"main.loadConfig", "main.crashInGoroutine"}
	if strings.Join(rep.FingerprintIn, ",") != strings.Join(want, ",") {
		t.Errorf("fingerprint frames %v", rep.FingerprintIn)
	}
	t.Logf("preview:\n%s", rep.Preview())
}

// checkPanicFrames checks the crashed goroutine of the panic-goroutine helper.
func checkPanicFrames(t *testing.T, rep *crash.Report) {
	t.Helper()
	if rep.Crashed == nil || len(rep.Crashed.Frames) < 2 {
		t.Fatalf("crashed goroutine %+v", rep.Crashed)
	}
	f0 := rep.Crashed.Frames[0]
	if f0.Function != "main.loadConfig" || f0.File != "main.go" || !f0.InApp || f0.Line == 0 {
		t.Errorf("top frame %+v", f0)
	}
	if rep.Crashed.Frames[1].Function != "main.crashInGoroutine" {
		t.Errorf("second frame %+v", rep.Crashed.Frames[1])
	}
	if rep.Crashed.CreatedBy == nil || rep.Crashed.CreatedBy.Function != "main.main" {
		t.Errorf("created by %+v", rep.Crashed.CreatedBy)
	}
	for _, f := range rep.Crashed.Frames {
		if strings.ContainsAny(f.File, `/\`) {
			t.Errorf("frame file is not a base name: %q", f.File)
		}
	}
}

func TestTracebackAllGroupsOthers(t *testing.T) {
	rep := collectOne(t, runHelper(t, helpers.v1, "panic-goroutine", "HELPER_TRACEBACK=all"))
	if rep.GoroutineCount < 5 {
		t.Fatalf("goroutine count %d", rep.GoroutineCount)
	}
	found := false
	for _, g := range rep.Others {
		if g.TopFrame == "main.idleWorker" && g.Count == 3 {
			found = true
		}
	}
	if !found {
		t.Errorf("idle workers not grouped: %+v", rep.Others)
	}
	if !strings.Contains(rep.Preview(), "3 x main.idleWorker") {
		t.Errorf("preview lacks group:\n%s", rep.Preview())
	}
}

func TestFatalConcurrentMapWrites(t *testing.T) {
	r := runHelper(t, helpers.v1, "fatal-map")
	if r.exit != 2 || !strings.Contains(r.stderr, "concurrent map writes") {
		t.Fatalf("exit %d stderr:\n%.300s", r.exit, r.stderr)
	}
	rep := collectOne(t, r)
	if rep.Kind != crash.KindFatal || rep.ExitClass != "fatal" {
		t.Fatalf("kind %s; raw:\n%s", rep.Kind, rep.RawScrubbed)
	}
	if !strings.Contains(strings.Join(rep.FingerprintIn, ","), "main.mapWriter") {
		t.Errorf("fingerprint frames %v", rep.FingerprintIn)
	}
	// The crash file lacks the "fatal error:" line (Go runtime behaviour);
	// the host fills it from the process's stderr tail.
	rep.AttachStderrTail(r.stderr, nil)
	if rep.Message != "concurrent map writes" {
		t.Errorf("message after AttachStderrTail = %q", rep.Message)
	}
	fp := rep.Fingerprint
	rep2 := collectOne(t, runHelper(t, helpers.v2, "fatal-map"))
	if rep2.Fingerprint != fp {
		t.Errorf("fatal fingerprint unstable: %s vs %s", fp, rep2.Fingerprint)
	}
	panicRep := collectOne(t, runHelper(t, helpers.v1, "panic-goroutine"))
	unlockRep := collectOne(t, runHelper(t, helpers.v1, "fatal-unlock"))
	if fp == panicRep.Fingerprint || fp == unlockRep.Fingerprint || panicRep.Fingerprint == unlockRep.Fingerprint {
		t.Errorf("distinct crashes share a fingerprint: map=%s panic=%s unlock=%s",
			fp, panicRep.Fingerprint, unlockRep.Fingerprint)
	}
}

func TestFatalUnlock(t *testing.T) {
	// The first frame asserted below is the one GOTRACEBACK=single prints
	// (system mode starts at runtime.fatal); do not inherit the caller's mode.
	r := runHelper(t, helpers.v1, "fatal-unlock", "GOTRACEBACK=single")
	rep := collectOne(t, r)
	if rep.Kind != crash.KindFatal || rep.Crashed == nil || rep.Crashed.Frames[0].Function != "internal/sync.fatal" {
		t.Fatalf("report %+v", rep)
	}
	if rep.FingerprintIn[0] != "main.unlockTwice" {
		t.Errorf("fingerprint frames %v", rep.FingerprintIn)
	}
}

func TestNilDeref(t *testing.T) {
	rep := collectOne(t, runHelper(t, helpers.v1, "nil-deref"))
	if rep.Kind != crash.KindPanic || !strings.Contains(rep.Message, "nil pointer dereference") ||
		!strings.Contains(rep.Signal, "SIGSEGV") {
		t.Errorf("report %+v", rep)
	}
	if rep.FingerprintIn[0] != "main.nilDeref" {
		t.Errorf("fingerprint frames %v", rep.FingerprintIn)
	}
}

func TestMonitorMode(t *testing.T) {
	file := collectOne(t, runHelper(t, helpers.v1, "panic-goroutine"))
	r := runHelper(t, helpers.v1, "monitor-panic-goroutine")
	if r.exit != 2 {
		t.Fatalf("exit %d", r.exit)
	}
	rep := collectOne(t, r)
	if rep.Kind != crash.KindPanic || rep.Fingerprint != file.Fingerprint {
		t.Errorf("monitor report kind %s fp %s (file mode fp %s)", rep.Kind, rep.Fingerprint, file.Fingerprint)
	}
	b, _ := os.ReadFile(filepath.Join(r.dir, r.session+crash.ExtMeta))
	if !strings.Contains(string(b), `"mode": "monitor"`) {
		t.Errorf("sidecar %s", b)
	}
	// A clean run in monitor mode leaves nothing behind and the child exits.
	clean := runHelper(t, helpers.v1, "monitor-clean")
	time.Sleep(200 * time.Millisecond)
	if reps, _ := crash.Collect(clean.dir, crash.CollectOptions{}); len(reps) != 0 {
		t.Errorf("clean monitor run produced %d reports", len(reps))
	}
}

func TestUncleanExitAndCleanExit(t *testing.T) {
	r := runHelper(t, helpers.v1, "exit-unclean")
	if r.exit != 1 {
		t.Fatalf("exit %d", r.exit)
	}
	reps, err := crash.Collect(r.dir, crash.CollectOptions{})
	if err != nil || len(reps) != 1 {
		t.Fatalf("%v %d", err, len(reps))
	}
	if reps[0].Kind != crash.KindUncleanExit || reps[0].Crashed != nil || reps[0].Fingerprint == "" {
		t.Errorf("report %+v", reps[0])
	}
	if !strings.Contains(reps[0].Preview(), "without shutting down cleanly") {
		t.Error("preview text")
	}

	c := runHelper(t, helpers.v1, "clean")
	if c.exit != 0 {
		t.Fatalf("clean exit %d: %s", c.exit, c.stderr)
	}
	if cleanReps, _ := crash.Collect(c.dir, crash.CollectOptions{}); len(cleanReps) != 0 {
		t.Errorf("clean run produced %d reports", len(cleanReps))
	}
	if entries, _ := os.ReadDir(c.dir); len(entries) != 0 {
		t.Errorf("clean run left files: %v", entries)
	}
}

func TestCollectIdempotentAndRemove(t *testing.T) {
	r := runHelper(t, helpers.v1, "panic-goroutine")
	a := collectOne(t, r)
	b := collectOne(t, r)
	if a.Fingerprint != b.Fingerprint {
		t.Error("collect not idempotent")
	}
	if err := crash.Remove(r.dir, a.SessionID); err != nil {
		t.Fatal(err)
	}
	if reps, _ := crash.Collect(r.dir, crash.CollectOptions{}); len(reps) != 0 {
		t.Errorf("after crash.Remove: %d reports", len(reps))
	}
	if err := crash.Remove(r.dir, "../etc"); err == nil {
		t.Error("Remove accepted a path")
	}
}

// writeFakeSession creates a dead session with crash text.
func writeFakeSession(t *testing.T, dir, id string, start time.Time, pid int, text string) {
	t.Helper()
	m := crash.Meta{
		SessionID:  id,
		Service:    "omniview",
		AppVersion: "0.1",
		StartTime:  start,
		OS:         "linux",
		Arch:       "amd64",
		PID:        pid,
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, id+crash.ExtMeta), b)
	writeFile(t, filepath.Join(dir, id+crash.ExtMarker), []byte(fmt.Sprintln(pid)))
	writeFile(t, filepath.Join(dir, id+crash.ExtCrash), []byte(text))
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

const fakePanic = "panic: boom\n\ngoroutine 1 [running]:\nmain.main()\n\t/home/u/x/main.go:5 +0x1d\n"

func TestLiveAndCurrentSessionsSkipped(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeFakeSession(t, dir, "live", now, os.Getppid(), "")     // parent process is alive
	writeFakeSession(t, dir, "current", now, 999999, fakePanic) // our own session id
	writeFakeSession(t, dir, "dead", now, 999999, fakePanic)
	tmpFile := filepath.Join(dir, ".tmp-123")
	writeFile(t, tmpFile, []byte("partial"))
	old := now.Add(-time.Hour)
	if err := os.Chtimes(tmpFile, old, old); err != nil {
		t.Fatal(err)
	}
	reps, err := crash.Collect(dir, crash.CollectOptions{
		CurrentSession: "current",
		Alive:          func(pid int) bool { return pid == os.Getppid() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 1 || reps[0].SessionID != "dead" {
		t.Fatalf("reports %v", reps)
	}
	if _, err = os.Stat(tmpFile); !os.IsNotExist(err) {
		t.Error("stale temp file kept")
	}
	if !crash.PIDAlive(os.Getpid()) || crash.PIDAlive(-1) {
		t.Error("pidAlive wrong")
	}
}

// capsNow is the fixed clock of TestCaps.
func capsNow() time.Time { return time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC) }

func capsOptions() crash.CollectOptions {
	return crash.CollectOptions{Now: capsNow, Alive: func(int) bool { return false }}
}

func TestCaps(t *testing.T) {
	t.Run("count and age", testCapsCountAndAge)
	t.Run("bytes", func(t *testing.T) {
		dir := t.TempDir()
		big := fakePanic + strings.Repeat("x", 4000)
		for i := range 5 {
			writeFakeSession(t, dir, fmt.Sprintf("b%d", i), capsNow().Add(-time.Duration(5-i)*time.Minute), 1, big)
		}
		o := capsOptions()
		o.MaxBytes = 10_000
		reps, _ := crash.Collect(dir, o)
		if len(reps) != 2 || reps[0].SessionID != "b3" {
			t.Fatalf("got %d reports", len(reps))
		}
	})
	t.Run("raw truncation", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeSession(t, dir, "huge", capsNow(), 1, fakePanic+strings.Repeat("y", 5000))
		o := capsOptions()
		o.MaxRawBytes = 1000
		reps, _ := crash.Collect(dir, o)
		if len(reps) != 1 || !reps[0].Truncated || reps[0].Message != "boom" {
			t.Fatalf("%+v", reps)
		}
	})
	t.Run("missing dir", func(t *testing.T) {
		reps, err := crash.Collect(filepath.Join(t.TempDir(), "nope"), capsOptions())
		if err != nil || reps != nil {
			t.Fatal(reps, err)
		}
	})
}

func testCapsCountAndAge(t *testing.T) {
	dir := t.TempDir()
	writeFakeSession(t, dir, "ancient", capsNow().Add(-40*24*time.Hour), 1, fakePanic)
	for i := range 25 {
		writeFakeSession(t, dir, fmt.Sprintf("s%02d", i), capsNow().Add(-time.Duration(25-i)*time.Hour), 1, fakePanic)
	}
	reps, err := crash.Collect(dir, capsOptions())
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != crash.DefaultMaxReports || reps[0].SessionID != "s05" || reps[19].SessionID != "s24" {
		t.Fatalf("got %d reports, first %s", len(reps), reps[0].SessionID)
	}
	if _, err = os.Stat(filepath.Join(dir, "ancient"+crash.ExtCrash)); !os.IsNotExist(err) {
		t.Error("30-day cap not applied")
	}
	if _, err = os.Stat(filepath.Join(dir, "s00"+crash.ExtMeta)); !os.IsNotExist(err) {
		t.Error("count cap left files")
	}
}

func TestInstallValidation(t *testing.T) {
	if _, err := crash.Install(t.TempDir(), crash.Options{Meta: crash.Meta{SessionID: "../escape"}}); err == nil {
		t.Error("invalid session id accepted")
	}
	if id := crash.NewSessionID(); !crash.ValidID(id) || len(id) != 36 || id[14] != '4' {
		t.Errorf("NewSessionID %q", id)
	}
}

func TestRunMonitor(t *testing.T) {
	dir := t.TempDir()
	if err := crash.RunMonitor(strings.NewReader(""), dir, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "s1"+crash.ExtCrash)); !os.IsNotExist(err) {
		t.Error("empty input wrote a crash file")
	}
	if err := crash.RunMonitor(strings.NewReader(fakePanic), dir, "s1"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "s1"+crash.ExtCrash)); string(b) != fakePanic {
		t.Errorf("crash file %q", b)
	}
	if err := crash.RunMonitor(strings.NewReader("x"), "", "s1"); err == nil {
		t.Error("missing dir accepted")
	}
	env := crash.MonitorEnv([]string{"PATH=/bin", "GOGC=off", "GOMEMLIMIT=1GiB", crash.EnvMonitor + "=0"}, "/d", "s")
	got := strings.Join(env, " ")
	if strings.Contains(got, "GOGC") || strings.Contains(got, "GOMEMLIMIT") ||
		!strings.Contains(got, crash.EnvMonitor+"=1") || !strings.Contains(got, "PATH=/bin") {
		t.Errorf("monitorEnv %v", env)
	}
}

func TestMonitorStillWritingSkipped(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeFakeSession(t, dir, "mon", now, 999999, "")
	// The parent (999999) is gone; its crash monitor (424242) is still running.
	writeFile(t, filepath.Join(dir, "mon"+crash.ExtMarker), []byte("999999\n424242\n"))
	alive := func(pid int) bool { return pid == 424242 }
	reps, err := crash.Collect(dir, crash.CollectOptions{Alive: alive})
	if err != nil || len(reps) != 0 {
		t.Fatalf("session with a live monitor collected: %v %v", reps, err)
	}
	reps, err = crash.Collect(dir, crash.CollectOptions{Alive: func(int) bool { return false }})
	if err != nil || len(reps) != 1 || reps[0].Kind != crash.KindUncleanExit {
		t.Fatalf("after the monitor exited: %v %v", reps, err)
	}
}

func TestStartingSessionKept(t *testing.T) {
	dir := t.TempDir()
	// prepare writes the marker before anything else: a session that has only
	// its marker so far belongs to a live process and must survive Collect.
	writeFile(t, filepath.Join(dir, "starting"+crash.ExtMarker), []byte("4242\n"))
	reps, err := crash.Collect(dir, crash.CollectOptions{Alive: func(pid int) bool { return pid == 4242 }})
	if err != nil || len(reps) != 0 {
		t.Fatalf("%v %v", reps, err)
	}
	if _, err = os.Stat(filepath.Join(dir, "starting"+crash.ExtMarker)); err != nil {
		t.Fatalf("marker of a starting session removed: %v", err)
	}
}

func TestReportScrubsFileNames(t *testing.T) {
	dir := t.TempDir()
	text := "panic: boom\n\ngoroutine 7 [running]:\nmain.f()\n\t/src/alice@example.com.go:5 +0x1d\n" +
		"created by main.main in goroutine 1\n\t/src/alice@example.com.go:9 +0x2d\n"
	writeFakeSession(t, dir, "s", capsNow(), 1, text)
	reps, _ := crash.Collect(dir, capsOptions())
	if len(reps) != 1 || reps[0].Crashed == nil || reps[0].Crashed.CreatedBy == nil {
		t.Fatalf("%+v", reps)
	}
	rep := reps[0]
	rep.RawScrubbed = ""
	js, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecrets(t, "report JSON", string(js))
	assertNoSecrets(t, "preview", rep.Preview())
	if rep.Crashed.Frames[0].File == "" || rep.Crashed.Frames[0].Line != 5 {
		t.Errorf("frame %+v", rep.Crashed.Frames[0])
	}
}

func TestScrubberCapMarksTruncation(t *testing.T) {
	dir := t.TempDir()
	// Fits MaxRawBytes (1 MiB) but not the scrubber's 64 KiB cap.
	writeFakeSession(t, dir, "big", capsNow(), 1, fakePanic+strings.Repeat("z", 70<<10))
	reps, _ := crash.Collect(dir, capsOptions())
	if len(reps) != 1 || !reps[0].Truncated {
		t.Fatalf("raw text cut by the scrubber but not marked truncated: %+v", reps)
	}
}

func TestAttachStderrTailOnlyForFatal(t *testing.T) {
	rep := &crash.Report{Kind: crash.KindUncleanExit}
	rep.AttachStderrTail("fatal error: something earlier\n", nil)
	if rep.Message != "" {
		t.Errorf("unclean exit got message %q", rep.Message)
	}
	rep = &crash.Report{Kind: crash.KindFatal}
	rep.AttachStderrTail("fatal error: concurrent map writes\n", nil)
	if rep.Message != "concurrent map writes" {
		t.Errorf("fatal message %q", rep.Message)
	}
}

// blockPath puts a non-empty directory at path, so removing path fails.
func blockPath(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveReportsFailure(t *testing.T) {
	dir := t.TempDir()
	writeFakeSession(t, dir, "s", capsNow(), 1, "")
	if err := os.Remove(filepath.Join(dir, "s"+crash.ExtCrash)); err != nil {
		t.Fatal(err)
	}
	blockPath(t, filepath.Join(dir, "s"+crash.ExtCrash))
	if err := crash.Remove(dir, "s"); err == nil {
		t.Error("Remove returned nil although a file stayed")
	}
	if _, err := os.Stat(filepath.Join(dir, "s"+crash.ExtMeta)); !os.IsNotExist(err) {
		t.Error("the other files of the session were not removed")
	}
}

func TestInstallFailureLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	blockPath(t, filepath.Join(dir, "s1"+crash.ExtCrash)) // the crash file cannot be created
	if _, err := crash.Install(dir, crash.Options{Meta: crash.Meta{SessionID: "s1"}}); err == nil {
		t.Fatal("Install succeeded")
	}
	for _, ext := range []string{crash.ExtMarker, crash.ExtMeta} {
		if _, err := os.Stat(filepath.Join(dir, "s1"+ext)); !os.IsNotExist(err) {
			t.Errorf("%s left after a failed Install", ext)
		}
	}
}

func TestCloseRetriesMarkerRemoval(t *testing.T) {
	dir := t.TempDir()
	s, err := crash.Install(dir, crash.Options{Meta: crash.Meta{SessionID: "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "s1"+crash.ExtMarker)
	if err = os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	blockPath(t, marker)
	if err = s.Close(); err == nil {
		t.Fatal("Close succeeded although the marker stayed")
	}
	if err = os.RemoveAll(marker); err != nil {
		t.Fatal(err)
	}
	writeFile(t, marker, []byte("1\n"))
	if err = s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Error("marker kept after a successful Close")
	}
}
