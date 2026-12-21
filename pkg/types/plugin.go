package types

import (
	"fmt"
	"io"
	"os"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// PluginInfo represents the display/API-facing view of a plugin.
// This type is safe to serialize to JSON for the frontend.
// Runtime fields (RPCClient, PluginClient) live in the host-only PluginRecord.
type PluginInfo struct {
	ID           string                  `json:"id"`
	Metadata     config.PluginMeta       `json:"metadata"`
	Phase        string                  `json:"phase"`
	Enabled      bool                    `json:"enabled"`
	DevMode      bool                    `json:"devMode"`
	DevPath      string                  `json:"devPath,omitempty"`
	Capabilities []capability.Capability `json:"capabilities"`
	LastError    string                  `json:"lastError,omitempty"`
}

// LoadPluginMetadata loads the metadata for a plugin from the given path.
//
// The plugin.yaml it opens is closed before the function returns, on every
// path: Windows refuses to rename or remove a plugin's directory while a file
// inside it is open, and waiting for the garbage collector to finalize the
// file would leave an update or an uninstall failing until it happens to run.
func LoadPluginMetadata(path string) (config.PluginMeta, error) {
	configFile, err := os.Open(path + "/plugin.yaml")
	if err != nil {
		return config.PluginMeta{}, fmt.Errorf("error loading plugin config file: %w", err)
	}

	return decodePluginMetadata(configFile)
}

// decodePluginMetadata decodes the manifest from configFile and closes it. A
// failure to close is returned only when the decode itself succeeded, so it
// never hides the reason the manifest could not be read.
func decodePluginMetadata(configFile io.ReadCloser) (settings config.PluginMeta, err error) {
	defer func() {
		if closeErr := configFile.Close(); closeErr != nil && err == nil {
			settings, err = config.PluginMeta{}, fmt.Errorf("error closing plugin config file: %w", closeErr)
		}
	}()

	if err = settings.Load(configFile); err != nil {
		return config.PluginMeta{}, fmt.Errorf("error parsing plugin config file: %w", err)
	}

	return settings, nil
}
