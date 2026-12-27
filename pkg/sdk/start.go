package sdk

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/state"
)

// installedManifest reads the manifest that the app holds of an installed or linked plugin, and names the keys that
// this SDK does not know.
func installedManifest(pluginID string) (config.PluginMeta, []string, error) {
	var meta config.PluginMeta
	root, err := state.OpenPluginRoot(pluginID)
	if err != nil {
		return meta, nil, err
	}
	defer root.Close()
	if err = state.RejectSymlink(root, "plugin.yaml"); err != nil {
		return meta, nil, err
	}
	file, err := root.Open("plugin.yaml")
	if err != nil {
		return meta, nil, err
	}
	defer file.Close()
	ignored, err := meta.LoadRunning(file)
	if err != nil {
		return meta, nil, err
	}
	if meta.ID != pluginID {
		return meta, nil, errors.New("plugin.yaml ID differs from requested plugin ID")
	}
	return meta, ignored, nil
}

// cannotStart ends a plugin that has no manifest to start from. Its author, who may have run it outside the app, reads
// what is wrong and where the manifest is looked for, not the stack of a panic. A variable, so that a test can see a
// refusal without ending.
//
//nolint:gochecknoglobals // A seam for tests.
var cannotStart = func(pluginID string, err error) {
	manifest := "plugins/<id>/plugin.yaml in the app's state folder"
	if root, unresolved := state.ResolveRoot(); unresolved == nil {
		manifest = filepath.Join(root, "plugins", pluginID, "plugin.yaml")
	}
	fmt.Fprintf(os.Stderr, "plugin %q cannot start: %v\n"+
		"Omniview puts a plugin's manifest at %s when it installs or links the plugin, before it starts it.\n",
		pluginID, err, manifest)
	os.Exit(1)
}
