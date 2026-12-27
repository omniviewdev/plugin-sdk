package pack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrHostUnknown is a --host that stands alone and does not say all of the app, so that nothing is known of the app and
// nothing is said of the plugin.
var ErrHostUnknown = errors.New("pack: nothing is known of the app of --host")

// errNoHostSDK is a folder that holds the app's index alone: a checkout's, or a package from before it named its SDK.
var errNoHostSDK = errors.New("it does not hold the SDK that the app is built with; give --host-sdk with it, the " +
	"folder of the plugin-sdk module that the host pins")

// contractFolder is the contract folder that --host names: the folder itself, or dist/contract where it is a
// @omniviewdev/runtime package.
func contractFolder(host string) string {
	if _, err := os.Stat(filepath.Join(host, indexName)); !errors.Is(err, fs.ErrNotExist) {
		return host
	}
	inside := filepath.Join(host, "dist", "contract")
	if _, err := os.Stat(filepath.Join(inside, indexName)); err != nil {
		return host
	}
	return inside
}

// hostAlone reads what --host names when there is no --host-sdk: a @omniviewdev/runtime package, or its dist/contract,
// which hold the index of the app and of its SDK. It gives the app and its contract folder, in which sdk is laid out as
// the SDK module is. Every error is an ErrHostUnknown.
func hostAlone(host string) (*App, string, error) {
	dir := contractFolder(host)
	app, err := ReadApp(dir)
	if err == nil && !app.WithSDK {
		err = errNoHostSDK
	}
	if err == nil {
		err = ofPackage(app, host, dir)
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s: %w", ErrHostUnknown, host, err)
	}
	return app, dir, nil
}

// ofPackage names the build of app: by the version of the package where host is one, which its contract then has to
// agree with, and by what the contract says of itself where host is the contract folder.
func ofPackage(app *App, host, dir string) error {
	version := app.index.Build.Version
	if dir != host {
		data, err := readFile(host, "package.json", maxAppBytes)
		if err != nil {
			return err
		}
		var held struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &held) != nil || held.Version == "" {
			return errors.New("its package.json does not say a version")
		}
		version = held.Version
	}
	return app.Of(version)
}
