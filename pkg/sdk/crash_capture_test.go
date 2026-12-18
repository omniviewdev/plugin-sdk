package sdk //nolint:testpackage // exercises the unexported installCrashCapture

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/crash"
)

func crashTestPlugin() *Plugin {
	return &Plugin{Log: logging.NewNop(), meta: config.PluginMeta{ID: "demo", Version: "1.2.3"}}
}

func sessionFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*"))
	require.NoError(t, err)
	return files
}

func TestInstallCrashCapture(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(crash.EnvMonitorDir, dir)
	t.Setenv(crash.EnvMonitor, "")

	closeCrash := crashTestPlugin().installCrashCapture()
	require.NotEmpty(t, sessionFiles(t, dir), "capture installed")
	closeCrash()
	assert.Empty(t, sessionFiles(t, dir), "clean close removes the session")
}

func TestInstallCrashCaptureSkipped(t *testing.T) {
	t.Run("no dir", func(t *testing.T) {
		t.Setenv(crash.EnvMonitorDir, "")
		crashTestPlugin().installCrashCapture()()
	})
	t.Run("monitor mode", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv(crash.EnvMonitorDir, dir)
		t.Setenv(crash.EnvMonitor, "1")
		crashTestPlugin().installCrashCapture()()
		assert.Empty(t, sessionFiles(t, dir))
	})
	t.Run("install failure continues", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(file, nil, 0o600))
		t.Setenv(crash.EnvMonitorDir, filepath.Join(file, "sub"))
		t.Setenv(crash.EnvMonitor, "")
		crashTestPlugin().installCrashCapture()()
	})
}
