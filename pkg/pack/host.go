package pack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/mod/semver"
)

// ErrHostUnknown is a --host that stands alone and does not say all of the app, so that nothing is known of the app and
// nothing is said of the plugin.
var ErrHostUnknown = errors.New("pack: nothing is known of the app of --host")

// runtimeName is the package that carries the contract of the app build that it was published with.
const runtimeName = "@omniviewdev/runtime"

// errNoHostSDK is a folder that holds the app's index alone: a checkout's, or a package from before it named its SDK.
var errNoHostSDK = errors.New("it does not hold the SDK that the app is built with; give --host-sdk with it, the " +
	"folder of the plugin-sdk module that the host pins")

// contractFolder is the contract folder that --host names beside --host-sdk: the folder itself, or where it holds no
// index, the dist/contract of a @omniviewdev/runtime package.
func contractFolder(host string) (string, error) {
	if _, err := os.Stat(filepath.Join(host, indexName)); !errors.Is(err, fs.ErrNotExist) {
		return host, nil
	}
	inside, found, err := packaged(host)
	if err != nil || !found {
		return host, err
	}
	return inside, nil
}

// packaged is the dist/contract in host, and whether it holds an index. Where that cannot be told, it is an error: a
// package is never read as another kind of folder.
func packaged(host string) (string, bool, error) {
	inside := filepath.Join(host, "dist", "contract")
	_, err := os.Stat(filepath.Join(inside, indexName))
	if errors.Is(err, fs.ErrNotExist) {
		return inside, false, nil
	}
	return inside, err == nil, err
}

// hostAlone reads what --host names when there is no --host-sdk: a @omniviewdev/runtime package, or its dist/contract,
// which hold the index of the app and of its SDK. It gives the app and its contract folder, in which sdk is laid out as
// the SDK module is. Every error is an ErrHostUnknown.
func hostAlone(host string) (*App, string, error) {
	app, dir, err := readHost(host)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s: %w", ErrHostUnknown, host, err)
	}
	return app, dir, nil
}

// readHost takes a folder that holds a dist/contract for a package, which then has to be the runtime and to agree with
// its contract on the version. Any other folder is the contract folder, whose own index says the build.
func readHost(host string) (*App, string, error) {
	dir, isPackage, err := packaged(host)
	if err != nil {
		return nil, "", err
	}
	version := ""
	if isPackage {
		if _, err := os.Stat(filepath.Join(host, indexName)); !errors.Is(err, fs.ErrNotExist) {
			return nil, "", errors.New("it holds index.json and dist/contract/index.json; give the one that is meant")
		}
		manifest, err := readFile(host, "package.json", maxAppBytes)
		if err != nil {
			return nil, "", err
		}
		if version, err = RuntimeVersion(manifest); err != nil {
			return nil, "", err
		}
	} else {
		dir = host
	}
	app, err := ReadApp(dir)
	if err != nil {
		return nil, "", err
	}
	if !app.WithSDK {
		return nil, "", errNoHostSDK
	}
	// A build says the same of itself in both of its files, and a package of it has that version.
	built := app.index.Build.Version
	switch {
	case app.said != "" && app.said != built || built != unreleased && !ExactVersion(built):
		return nil, "", errors.New("its app.json and index.json do not name one build")
	case isPackage && built == unreleased:
		return nil, "", fmt.Errorf("%w: it is %s of a build from a checkout; give its dist/contract folder",
			ErrOtherBuild, version)
	case isPackage && built != version:
		return nil, "", ErrOtherBuild
	}
	return app, dir, app.Of(built)
}

// ExactVersion says whether version is one version, which never changes, with nothing else in it.
func ExactVersion(version string) bool { return semver.Canonical("v"+version) == "v"+version }

// RuntimeVersion is the version in the package.json of the runtime, and an error where it is of another package.
func RuntimeVersion(manifest []byte) (string, error) {
	var held struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(manifest, &held) != nil || held.Name != runtimeName || !ExactVersion(held.Version) {
		return "", errors.New("its package.json is not that of a version of " + runtimeName)
	}
	return held.Version, nil
}
