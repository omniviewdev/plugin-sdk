package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testBuilt(t *testing.T, lost string) string {
	bin := filepath.Join(t.TempDir(), "lost-"+lost)
	out, err := exec.Command(
		"go",
		"build",
		"-ldflags",
		"-X main.pluginVersion=1 -X main.lost="+lost,
		"-o",
		bin,
		".",
	).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return bin
}

// Points that TestKilledAtEachPoint does not use. The work goes on in the backend for 1.5 s.
func TestKilledDuringALook(t *testing.T) {
	for _, c := range []struct{ who, point string }{
		{"plugin", "plugin while looking"}, {"plugin", "plugin while asked for the account"},
		{"host", "host before a look is saved"}, {"host", "host after a look is saved"},
	} {
		for _, mark := range []bool{true, false} {
			t.Run(fmt.Sprint(c.point, ", mark ", mark), func(t *testing.T) {
				w := newWorld(t)
				w.press("r1", map[string]any{"text": "hunter2", "mark": mark, "durMs": 1500})
				require.True(t, w.run("r1").Open)
				w.arm(c.who, "kill "+c.point)
				if c.who == "host" {
					_ = w.host.Wait()
					w.startHost()
				} else {
					fired := func() bool {
						_, err := os.Stat(filepath.Join(w.dir, "plugin.fault"))
						return err != nil
					}
					require.Eventually(t, fired, 5*time.Second, 5*time.Millisecond)
					require.Eventually(t, func() bool { return w.pluginPID() != 0 }, 5*time.Second, 10*time.Millisecond)
				}
				r := w.settles("r1", 12*time.Second)
				w.pluginPID()
				t.Log(r.Words, r.Looks)
				require.Equal(t, "Created", r.Words)
				require.Len(t, w.world().Arrivals, 1)
			})
		}
	}
}

// The plugin is killed while it is asked for the account in front of the question and of the write.
func TestKilledWhileAskedForTheAccount(t *testing.T) {
	w := newWorld(t)
	w.arm("plugin", "kill plugin while asked for the account")
	r := w.press("r1", map[string]any{"text": "a"})
	t.Log(r.Reason, "|", r.Words)
	require.Empty(t, w.world().Arrivals)
	require.Empty(t, w.run("r1").Press)
}

// Host and plugin both end while the backend works.
func TestBothAreKilled(t *testing.T) {
	w := newWorld(t)
	w.press("r1", map[string]any{"text": "a", "durMs": 1500})
	pid := w.pluginPID()
	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
	require.NoError(t, w.host.Process.Kill())
	_ = w.host.Wait()
	w.startHost()
	require.Equal(t, "Created", w.settles("r1", 12*time.Second).Words)
	require.Len(t, w.world().Arrivals, 1)
}

// An open run, a version that lost something, and the good version again.
func TestAVersionThatLostSomething(t *testing.T) {
	for _, lost := range []string{"Create", "ObserveRun", "Reached"} {
		t.Run(lost, func(t *testing.T) {
			bin := testBuilt(t, lost)
			w := newWorld(t)
			swap := func(bin string) {
				old := w.pluginPID()
				require.NoError(t, w.call("POST", "/plugin?bin="+bin, nil, nil))
				require.NoError(t, syscall.Kill(old, syscall.SIGKILL))
				require.Eventually(t, func() bool { return w.pluginPID() != old }, 15*time.Second, 10*time.Millisecond)
			}
			w.press("r1", map[string]any{"text": "a", "mark": true, "durMs": 5000})
			require.True(t, w.run("r1").Open)
			swap(bin)
			time.Sleep(600 * time.Millisecond)
			t.Log("with the version that lost", lost, ":", w.run("r1").Words, "open", w.run("r1").Open)
			swap(w.bin)
			r := w.settles("r1", 12*time.Second)
			t.Log("with the good version again:", r.Words)
			require.Equal(t, "Created", r.Words)
			require.Len(t, w.world().Arrivals, 1)
		})
	}
}

// The plugin is stopped, not ended: it hears nothing and closes nothing. Then it goes on.
func TestAStoppedPlugin(t *testing.T) {
	w := newWorld(t, "R2_CALL_LIMIT=1s")
	w.arm("plugin", "stop plugin after backend")
	r := w.press("r1", map[string]any{"text": "a"})
	t.Log(r.Words, r.Paused)
	require.NoError(t, syscall.Kill(w.pluginPID(), syscall.SIGCONT))
	require.Equal(t, "Created", w.settles("r1", 12*time.Second).Words)
	require.Len(t, w.world().Arrivals, 1)
}
