// Command pkg is the backend of the plugin. The app builds a linked folder with `go build ./pkg` and starts what that
// makes.
package main

import (
	"fmt"
	"os"

	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

func main() {
	provider, err := newProvider()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	plugin := sdk.NewPlugin(sdk.PluginOpts{ID: pluginID})
	sdk.RegisterResourcePlugin(plugin, provider)
	// Serve returns when the app ends the plugin.
	plugin.Serve()
}
