// Command crashhelper is a test fixture for package crash: it installs crash
// capture and then crashes (or exits) in a chosen way.
//
//	crashhelper <dir> <mode>
//
// Modes: panic-goroutine, fatal-map, fatal-unlock, nil-deref, exit-unclean, clean.
// Prefix a mode with "monitor-" to use StartMonitor instead of Install, or
// with "tee-" to use StartMonitor with TeeStderr.
// Mode kill-monitor (with "tee-") kills the monitor, waits for the fallback to
// file mode, writes to stderr and panics.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/crash"
)

// Exit codes; the tests read them.
const (
	exitInstall = 3
	exitClose   = 4
	exitUsage   = 64
)

// wantArgs is the program name plus <dir> and <mode>.
const wantArgs = 3

const (
	idleWorkers = 3
	mapWriters  = 4
	mapKeys     = 1024
	settleTime  = 10 * time.Millisecond

	markerFields  = 2
	fallbackPolls = 500
)

func main() {
	crash.RunMonitorIfRequested()
	if len(os.Args) < wantArgs {
		fmt.Fprintln(os.Stderr, "usage: crashhelper <dir> <mode>")
		os.Exit(exitUsage)
	}
	dir, mode := os.Args[1], os.Args[2]
	opts := crash.Options{Meta: crash.Meta{
		SessionID:  os.Getenv("HELPER_SESSION"),
		Service:    "omniview.plugin.crashhelper",
		PluginID:   "crashhelper",
		AppVersion: "1.2.3-test",
		Channel:    "dev",
	}, Traceback: os.Getenv("HELPER_TRACEBACK")}
	var (
		sess *crash.Session
		err  error
	)
	switch {
	case strings.HasPrefix(mode, "tee-"):
		mode = strings.TrimPrefix(mode, "tee-")
		opts.TeeStderr = true
		sess, err = crash.StartMonitor(dir, opts)
	case strings.HasPrefix(mode, "monitor-"):
		mode = strings.TrimPrefix(mode, "monitor-")
		sess, err = crash.StartMonitor(dir, opts)
	default:
		sess, err = crash.Install(dir, opts)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "install:", err)
		os.Exit(exitInstall)
	}
	fmt.Fprintln(os.Stdout, sess.ID())

	// A few parked goroutines so "other goroutines" has content.
	for range idleWorkers {
		go idleWorker()
	}
	time.Sleep(settleTime)

	switch mode {
	case "panic-goroutine":
		go crashInGoroutine()
		select {} // never return from main: that could exit 0 before the panic prints
	case "fatal-map":
		concurrentMapWrites()
	case "fatal-unlock":
		unlockTwice()
	case "nil-deref":
		nilDeref(nil)
	case "kill-monitor":
		killMonitor(dir, sess.ID())
		fmt.Fprintln(os.Stderr, "still alive after monitor died")
		go crashInGoroutine()
		select {}
	case "exit-unclean":
		os.Exit(1)
	case "clean":
		if err = sess.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "close:", err)
			os.Exit(exitClose)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown mode", mode)
		os.Exit(exitUsage)
	}
}

// killMonitor kills the crash monitor and waits until the session has
// switched to file mode (the marker loses its second line).
func killMonitor(dir, session string) {
	marker := filepath.Join(dir, session+".running")
	b, _ := os.ReadFile(marker) //nolint:gosec // G703: test fixture, dir is the test temp dir.
	f := strings.Fields(string(b))
	if len(f) < markerFields {
		fmt.Fprintln(os.Stderr, "no monitor pid in marker")
		os.Exit(exitInstall)
	}
	pid, _ := strconv.Atoi(f[1])
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
	for range fallbackPolls {
		time.Sleep(settleTime)
		b, _ = os.ReadFile(marker) //nolint:gosec // G703: test fixture, dir is the test temp dir.
		if len(strings.Fields(string(b))) == 1 {
			return
		}
	}
	fmt.Fprintln(os.Stderr, "fallback did not happen")
	os.Exit(exitInstall)
}

func idleWorker() { select {} }

func crashInGoroutine() {
	loadConfig()
}

func loadConfig() {
	panic("failed to load /home/alice/.kube/config for alice@example.com " +
		"(context arn:aws:eks:us-east-1:123456789012:cluster/prod)")
}

// concurrentMapWrites races writers that all run in their own goroutines, so
// the crashing stack is the same whichever writer the runtime catches.
func concurrentMapWrites() {
	m := map[int]int{}
	for range mapWriters {
		go mapWriter(m)
	}
	select {}
}

func mapWriter(m map[int]int) {
	for i := 0; ; i++ {
		m[i%mapKeys] = i
	}
}

func unlockTwice() {
	var mu sync.Mutex
	mu.Lock()
	mu.Unlock() //nolint:staticcheck // SA2001: the empty critical section is the point; the next Unlock is the crash.
	mu.Unlock() // fatal error: sync: unlock of unlocked mutex (a runtime throw)
}

type node struct{ next *node }

func nilDeref(n *node) { fmt.Fprintln(os.Stdout, n.next) }
