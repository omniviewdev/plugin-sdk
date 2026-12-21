package credential_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

func TestCredentialRegistration(t *testing.T) {
	p := newRegistrationPlugin(t)
	if _, registered := p.GetPluginMap()["credential"]; registered {
		t.Fatal("manifest declaration registered the credential transport")
	}
	opts := credential.PluginOpts{Slots: []credential.Slot{{Name: "api", Accepts: []string{"core.bearer/v1"}}}}
	if err := credential.RegisterPlugin(nil, opts); err == nil {
		t.Fatal("nil plugin registration succeeded")
	}
	if err := credential.RegisterPlugin(p, credential.PluginOpts{}); err == nil {
		t.Fatal("empty registration succeeded")
	}
	if _, registered := p.GetPluginMap()["credential"]; registered {
		t.Fatal("failed registration installed the credential transport")
	}
	if err := credential.RegisterPlugin(p, opts); err != nil {
		t.Fatal(err)
	}
	installed := p.GetPluginMap()["credential"]
	if installed == nil {
		t.Fatal("successful registration did not install the credential transport")
	}
	if err := credential.RegisterPlugin(p, opts); err == nil || p.GetPluginMap()["credential"] != installed {
		t.Fatal("duplicate credential registration must fail without replacing the original transport")
	}
}

func newRegistrationPlugin(t *testing.T) *sdk.Plugin {
	t.Helper()
	root := t.TempDir()
	testutil.SetHome(t, root)
	t.Setenv("OMNIVIEW_STATE_DIR", root)
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	const id = "codec-probe"
	dir := filepath.Join(root, "plugins", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("id: " + id + "\nversion: 1.0.0\ncapabilities: [credential]\n")
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	oldLogger := logging.Default()
	t.Cleanup(func() { logging.SetDefault(oldLogger) })
	return sdk.NewPlugin(sdk.PluginOpts{ID: id})
}

// Each cold binary links identical probe messages with a different SDK import.
// Re-running the current test executable would initialize every import at once.
func TestCredentialAuthorImportMatchesSDKCodec(t *testing.T) {
	sdkAdmission := codecProbe(t, "sdk.go")
	strict := "omniview.sdk.hostconnections.v1.CallRequest accepted=false retained=false"
	if !bytes.Contains(sdkAdmission, []byte(strict)) ||
		!bytes.Contains(sdkAdmission, []byte("omniview.activity.v1.BindRequest accepted=true retained=true")) {
		t.Fatalf("SDK probe did not exercise both strict and stock decoder paths:\n%s", sdkAdmission)
	}
	authorAdmission := codecProbe(t, "author.go")
	if !bytes.Equal(authorAdmission, sdkAdmission) {
		t.Fatalf("credential import changed SDK admission:\ncredential:\n%s\nSDK:\n%s", authorAdmission, sdkAdmission)
	}
	if harnessAdmission := codecProbe(t, "harness.go"); !bytes.Equal(harnessAdmission, sdkAdmission) {
		t.Fatalf("unmounted harness changed admission:\nharness:\n%s\nSDK:\n%s", harnessAdmission, sdkAdmission)
	}
}

// A hang guard for a cold build, not a verdict. A healthy probe finishes in seconds.
const probeHangGuard = 10 * time.Minute

// How long to wait for the pipes after the deadline killed the go command.
const probeWaitDelay = 10 * time.Second

// How long a killed probe needs after that to report itself.
const probeReportReserve = 5 * time.Second

// probeDeadline is when a probe which started at start must be killed: after the hang guard, but never so
// late that the test binary's own deadline (go test's -timeout, ten minutes by default for the whole package)
// fires before the killed command was waited for and the failure was reported. A binary which panics on its
// deadline names no probe at all.
func probeDeadline(start time.Time, guard time.Duration, testEnd time.Time, limited bool) time.Time {
	deadline := start.Add(guard)
	if limited {
		if latest := testEnd.Add(-(probeWaitDelay + probeReportReserve)); latest.Before(deadline) {
			deadline = latest
		}
	}
	return deadline
}

func TestProbeDeadlineLeavesRoomToKillWaitAndReport(t *testing.T) {
	start := time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)
	reserve := probeWaitDelay + probeReportReserve
	for _, tc := range []struct {
		name    string
		end     time.Time
		limited bool
		want    time.Time
	}{
		{"no test deadline", time.Time{}, false, start.Add(probeHangGuard)},
		{"distant test deadline", start.Add(time.Hour), true, start.Add(probeHangGuard)},
		{"the default ten minutes", start.Add(10 * time.Minute), true, start.Add(10*time.Minute - reserve)},
		{"a near test deadline", start.Add(time.Minute), true, start.Add(time.Minute - reserve)},
		{"no room left", start.Add(5 * time.Second), true, start.Add(5*time.Second - reserve)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := probeDeadline(start, probeHangGuard, tc.end, tc.limited)
			if !got.Equal(tc.want) {
				t.Fatalf("the probe would be killed at %v, want %v", got.Sub(start), tc.want.Sub(start))
			}
			if tc.limited && got.After(tc.end.Add(-reserve)) {
				t.Fatal("the probe is killed too late for its cleanup and report to fit before the test deadline")
			}
		})
	}
}

func codecProbe(t *testing.T, imports string) []byte {
	t.Helper()
	const dir = "testdata/codecprobe/"
	testEnd, limited := t.Deadline()
	ctx, cancel := context.WithDeadline(t.Context(), probeDeadline(time.Now(), probeHangGuard, testEnd, limited))
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "run", dir+"main.go", dir+imports)
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	cmd.WaitDelay = probeWaitDelay // A killed go command can leave its child holding the pipes.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			t.Fatalf("cold %s probe did not finish before its deadline (%v):\n%s", imports, ctx.Err(), stderr.Bytes())
		}
		t.Fatalf("cold %s probe: %v\n%s", imports, err, stderr.Bytes())
	}
	return out
}
