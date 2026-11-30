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
	if !bytes.Contains(sdkAdmission, []byte("omniview.sdk.tools.v2.ListToolsRequest accepted=false retained=false")) ||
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

func codecProbe(t *testing.T, imports string) []byte {
	t.Helper()
	const dir = "testdata/codecprobe/"
	ctx, cancel := context.WithTimeout(t.Context(), probeHangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "run", dir+"main.go", dir+imports)
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	cmd.WaitDelay = probeWaitDelay // A killed go command can leave its child holding the pipes.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("cold %s probe: %v\n%s", imports, err, stderr.Bytes())
	}
	return out
}
