package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// world is the processes of one test. Only pids that it recorded are ever ended.
type world struct {
	t             *testing.T
	dir, bin      string
	host, backend *exec.Cmd
	env           []string
	plugins       map[int]bool
	hostLog       *bytes.Buffer
}

func built(t *testing.T, version string) string {
	t.Helper()
	bin := filepath.Join(os.TempDir(), "r2real-test-"+strconv.Itoa(os.Getpid())+"-v"+version)
	if _, err := os.Stat(bin); err == nil {
		return bin
	}
	out, err := exec.Command(
		"go",
		"build",
		"-ldflags",
		"-X main.pluginVersion="+version,
		"-o",
		bin,
		".",
	).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return bin
}

func TestMain(m *testing.M) {
	code := m.Run()
	for _, v := range []string{"1", "2"} {
		_ = os.Remove(filepath.Join(os.TempDir(), "r2real-test-"+strconv.Itoa(os.Getpid())+"-v"+v))
	}
	os.Exit(code)
}

func newWorld(t *testing.T, env ...string) *world {
	t.Helper()
	dir, err := os.MkdirTemp("", "r2w")
	require.NoError(t, err)
	dir, _ = filepath.EvalSymlinks(dir)
	w := &world{t: t, dir: dir, bin: built(t, "1"), plugins: map[int]bool{}, env: env}
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "app/plugins", pluginID), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app/plugins", pluginID, "plugin.yaml"),
		[]byte("id: r2real\nname: R2\nversion: 0.1.0\ndescription: x\ncapabilities: [resource]\n"), 0o600))
	t.Cleanup(w.end)
	w.startBackend()
	w.startHost()
	return w
}

func (w *world) end() {
	for _, c := range []*exec.Cmd{w.host, w.backend} {
		if c != nil && c.Process != nil && c.ProcessState == nil {
			_ = c.Process.Signal(syscall.SIGCONT)
			_ = c.Process.Kill()
			_, _ = c.Process.Wait()
		}
	}
	for pid := range w.plugins {
		_ = syscall.Kill(pid, syscall.SIGCONT)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	_ = os.RemoveAll(w.dir)
}

func (w *world) startBackend() {
	w.backend = exec.Command(w.bin, "backend", w.dir)
	w.backend.Stderr = os.Stderr
	require.NoError(w.t, w.backend.Start())
	require.Eventually(w.t, func() bool {
		raw, err := os.ReadFile(filepath.Join(w.dir, "backend.addr"))
		if err != nil {
			return false
		}
		res, err := http.Get("http://" + string(raw) + "/world")
		if err == nil {
			res.Body.Close()
		}
		return err == nil
	}, 5*time.Second, 5*time.Millisecond)
}

func (w *world) url() string {
	raw, _ := os.ReadFile(filepath.Join(w.dir, "backend.addr"))
	return "http://" + string(raw)
}

func (w *world) startHost() {
	_ = os.Remove(filepath.Join(w.dir, "host.addr"))
	w.hostLog = &bytes.Buffer{}
	w.host = exec.Command(w.bin, "host", w.dir, w.bin, w.url())
	w.host.Env = append(append(
		os.Environ(),
		"OMNIVIEW_STATE_DIR="+filepath.Join(w.dir, "app"),
		"R2_FAULT="+filepath.Join(
			w.dir,
			"host.fault",
		),
		"R2_PLUGIN_FAULT="+filepath.Join(w.dir, "plugin.fault"),
	), w.env...)
	w.host.Stderr = w.hostLog
	require.NoError(w.t, w.host.Start())
	require.Eventually(
		w.t,
		func() bool { _, err := os.Stat(filepath.Join(w.dir, "host.addr")); return err == nil },
		15*time.Second,
		5*time.Millisecond,
		"%s",
		w.hostLog,
	)
	w.pluginPID()
}

func (w *world) pluginPID() int {
	var info struct{ Pid int }
	if w.call("GET", "/info", nil, &info) == nil {
		w.plugins[info.Pid] = true
	}
	return info.Pid
}

func (w *world) call(method, path string, body, into any) error {
	addr, err := os.ReadFile(filepath.Join(w.dir, "host.addr"))
	if err != nil {
		return err
	}
	return ask(method, "http://"+string(addr)+path, body, into)
}

func ask(method, url string, body, into any) error {
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, url, bytes.NewReader(raw))
	res, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if into == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		return nil
	}
	return json.NewDecoder(res.Body).Decode(into)
}

func (w *world) arm(who, act string) {
	require.NoError(w.t, os.WriteFile(filepath.Join(w.dir, who+".fault"), []byte(act), 0o600))
}

type seen struct {
	Items    []item    `json:"Items"`
	Arrivals []arrival `json:"Arrivals"`
}

func (w *world) world() seen {
	var b seen
	require.NoError(w.t, ask("GET", w.url()+"/world", nil, &b))
	return b
}

func (w *world) run(id string) run {
	var all map[string]run
	_ = w.call("GET", "/runs", nil, &all)
	return all[id]
}

func (w *world) settles(id string, within time.Duration) run {
	var r run
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if r = w.run(id); r.Press != "" && !r.Open {
			break
		}
	}
	return r
}

func (w *world) press(id string, in map[string]any) run {
	var r run
	_ = w.call("POST", "/press?id="+id, in, &r)
	return r
}

func (w *world) fault(point, act string, times int) {
	require.NoError(
		w.t,
		ask(
			"POST",
			w.url()+"/fault?times="+strings.Repeat(
				"x",
				times,
			)+"&act="+strings.ReplaceAll(
				act,
				" ",
				"%20",
			)+"&point="+strings.ReplaceAll(
				point,
				" ",
				"%20",
			),
			nil,
			nil,
		),
	)
}

func (w *world) reads(id, words string) {
	w.t.Helper()
	require.Eventually(
		w.t,
		func() bool { return w.run(id).Words == words },
		8*time.Second,
		5*time.Millisecond,
		"%s reads %q",
		id,
		w.run(id).Words,
	)
}

// Every process is ended with SIGKILL at each point, with a backend that keeps marks and one that does not.
func TestKilledAtEachPoint(t *testing.T) {
	for _, c := range []struct{ who, point string }{
		{"host", "host before save"}, {"host", "host after save"}, {"host", "host while sending"},
		{"host", "host before the answer is saved"},
		{"plugin", "plugin before backend"}, {"plugin", "plugin after backend"},
		{"backend", "before commit"}, {"backend", "after commit"},
	} {
		for _, mark := range []bool{true, false} {
			for _, dur := range []int{0, 1500} {
				t.Run(fmt.Sprintf("%s, mark %v, %d ms", c.point, mark, dur), func(t *testing.T) {
					killedAt(t, c.who, c.point, mark, dur)
				})
			}
		}
	}
}

// killedAt ends one process at one point, lets the same press come again, and holds the end to what the backend has.
func killedAt(t *testing.T, who, point string, mark bool, dur int) {
	t.Helper()
	w := newWorld(t)
	in := map[string]any{"text": "hunter2", "mark": mark, "durMs": dur}
	if who == "backend" {
		w.fault(point, "kill", 1)
	} else {
		w.arm(who, "kill "+point)
	}
	w.press("r1", in)
	switch who {
	case "backend":
		_ = w.backend.Wait()
		w.startBackend()
	case "host":
		_ = w.host.Wait()
		w.startHost()
	}
	// The same press comes again: the window was restored, or a person presses twice.
	w.press("r1", in)
	r, b := w.settles("r1", 10*time.Second), w.world()
	var info struct{ Refused string }
	_ = w.call("GET", "/info", nil, &info)
	t.Logf("posts %d, items %d, %s, looks %d %s", len(b.Arrivals), len(b.Items), r.Words, r.Looks, info.Refused)
	require.False(t, r.Open)
	require.LessOrEqual(t, len(b.Arrivals), 1, "sent twice")
	switch {
	case point == "host before save": // No record, so nothing was sent, and the second press is the first.
		require.Equal(t, "Created", r.Words)
	case len(b.Items) == 1 && mark:
		require.Equal(t, "Created", r.Words)
		require.Equal(t, "item-1", r.Address)
	case len(b.Items) == 0:
		require.Equal(t, "Not known if it was created", r.Words)
	default:
		require.NotEqual(t, "refused", string(r.Outcome), "it exists")
	}
	files, _ := filepath.Glob(filepath.Join(w.dir, "runs", "*.json"))
	require.Len(t, files, 1)
	raw, err := os.ReadFile(files[0])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "hunter2")
}

// The host gives a begin up and the plugin lives: its answer is not lost.
func TestAnswerAfterTheHostGaveUp(t *testing.T) {
	ends := map[string]string{"hang": "Created", "hang and refuse": "Not created: The backend refused it"}
	for act, words := range ends {
		w := newWorld(t, "R2_CALL_LIMIT=1s")
		w.fault("before commit", act, 1)
		w.press("r1", map[string]any{"text": "a"})
		require.True(t, w.run("r1").Open) // "Checking", or "Creating" once the plugin has said that it still works.
		r := w.settles("r1", 10*time.Second)
		require.Equal(t, words, r.Words)
		require.Len(t, w.world().Arrivals, 1)
	}
}

// A plugin of another version takes over a run.
func TestAnotherVersionTakesOver(t *testing.T) {
	w := newWorld(t)
	swap := func(bin string) {
		old := w.pluginPID()
		require.NoError(t, w.call("POST", "/plugin?bin="+bin, nil, nil))
		require.NoError(t, syscall.Kill(old, syscall.SIGKILL))
		require.Eventually(t, func() bool { return w.pluginPID() != old }, 10*time.Second, 10*time.Millisecond)
	}
	later := built(t, "2") // Before the press: a slow machine builds longer than the job takes.
	w.press("r1", map[string]any{"text": "a", "durMs": 15000})
	require.EqualValues(t, 1, w.run("r1").Format)
	swap(later)
	require.Eventually(t, func() bool { return w.run("r1").Format == 2 }, 10*time.Second, 10*time.Millisecond)
	swap(w.bin)
	w.reads("r1", "This version of the plugin cannot read it")
	time.Sleep(2 * timeToEnd)
	require.True(t, w.run("r1").Open, "a pause was counted")
	swap(later)
	require.Equal(t, "Created", w.settles("r1", 30*time.Second).Words)
	require.Len(t, w.world().Arrivals, 1)
}

func TestPressWhileThePluginIsDown(t *testing.T) {
	w := newWorld(t)
	require.NoError(t, w.call("POST", "/plugin?bin=/nowhere", nil, nil)) // It does not come back.
	require.NoError(t, syscall.Kill(w.pluginPID(), syscall.SIGKILL))
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, "The plugin is not running. Nothing was sent", w.press("r1", map[string]any{"text": "a"}).Reason)
	require.Empty(t, w.run("r1").Press, "a run was made")
	require.Empty(t, w.world().Arrivals)
}

func TestTheAccountIsHeldTo(t *testing.T) {
	w := newWorld(t)
	require.Equal(t, "The connection reaches another account. Nothing was sent.", func() string {
		var r run
		_ = w.call("POST", "/press?id=r0&place=account:B", map[string]any{"text": "a"}, &r)
		return r.Reason
	}())
	w.fault("account", "sign in", 1)
	require.Equal(
		t,
		"Could not check which account this is. Nothing was sent",
		w.press("r1", map[string]any{"text": "a"}).Reason,
	)
	require.Empty(t, w.world().Arrivals)

	w.press("r2", map[string]any{"text": "a", "durMs": 1500})
	require.NoError(t, ask("POST", w.url()+"/account?is=B", nil, nil))
	w.reads("r2", "The connection now reaches another account. Not checked")
	time.Sleep(2 * timeToEnd)
	require.True(t, w.run("r2").Open)
	require.NoError(t, ask("POST", w.url()+"/account?is=A", nil, nil))
	require.Equal(t, "Created", w.settles("r2", 5*time.Second).Words)
}

func TestAPauseIsNoEnd(t *testing.T) {
	w := newWorld(t)
	w.press("r1", map[string]any{"text": "a", "durMs": 300})
	w.fault("read", "sign in", 20)
	w.reads("r1", "Sign in to see how it stands")
	require.Equal(t, "Created", w.settles("r1", 15*time.Second).Words)
}

// One look hangs, and the others go on.
func TestOneSlowRunDelaysNoOther(t *testing.T) {
	w := newWorld(t)
	w.fault("read", "hang", 1)
	w.press("slow", map[string]any{"text": "a", "durMs": 100})
	time.Sleep(400 * time.Millisecond)
	at := time.Now()
	w.press("quick", map[string]any{"text": "a", "durMs": 300})
	require.Equal(t, "Created", w.settles("quick", 5*time.Second).Words)
	require.Less(t, time.Since(at), 2*time.Second)
	require.True(t, w.run("slow").Open)
}

// After a start, forty runs are due at once, and each report has a record of 1 MiB.
func TestHeavyRecords(t *testing.T) {
	w := newWorld(t)
	for i := range 40 {
		w.press(fmt.Sprint("h", i), map[string]any{"text": "a", "durMs": 4000, "heavy": 1 << 20})
	}
	require.NoError(t, w.host.Process.Kill())
	_ = w.host.Wait()
	w.startHost()
	for i := range 40 {
		require.Equal(t, "Created", w.settles(fmt.Sprint("h", i), 15*time.Second).Words)
	}
	require.Len(t, w.world().Arrivals, 40)
}

// The plugin of the design, whole, through real processes. Its deletes go by today's arm.
func TestTheSimplePlugin(t *testing.T) {
	w := newWorld(t, "R2_SIMPLE=1")
	gone := func(item string) string {
		var words string
		require.NoError(t, w.call("POST", "/delete?item="+item, nil, &words))
		return words
	}
	r := w.press("r1", map[string]any{"text": "a"})
	require.Equal(t, "Created", w.settles("r1", 2*time.Second).Words)
	require.Equal(t, "item-1", r.Address)
	w.fault("before commit", "refuse", 1)
	w.press("r2", map[string]any{"text": "b"})
	require.Equal(t, "Not created: the store refused it", w.run("r2").Words)
	w.fault("delete", "refuse", 1)
	require.Equal(t, "Not deleted: the store refused it", gone("item-1"))
	require.Equal(t, "Deleted", gone("item-1"))
	require.Equal(t, "Not deleted: the store does not have it", gone("item-1"))
	w.fault("after commit", "drop", 1)
	w.press("r3", map[string]any{"text": "c"})
	require.Equal(
		t,
		"Not known if it was created",
		w.settles("r3", 2*time.Second).Words,
	) // At once: it has no ObserveRun.
	require.Len(t, w.world().Arrivals, 3)
}

func TestTwoHosts(t *testing.T) {
	w := newWorld(t)
	second := exec.Command(w.bin, "host", w.dir, w.bin, w.url())
	out, err := second.CombinedOutput()
	require.Error(t, err)
	require.Contains(t, string(out), "another instance holds the lock")
}
