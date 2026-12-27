package release

import (
	"os"
	"regexp"
)

// templateGoMod is the go.mod of the template of a plugin with a backend. It requires the SDK of the release, so that a
// plugin that the ov of a release writes is built with that release.
const templateGoMod = "templates/resource/go.mod.txt"

// sdkRequire finds the SDK that a go.mod requires where it stands, so that the file is edited and nothing else of it
// changes.
var sdkRequire = regexp.MustCompile(`(github\.com/omniviewdev/plugin-sdk )(v[0-9][0-9A-Za-z.+-]*)`)

// sdkPin is what a release does about the SDK that the template requires: nothing when it is the release's.
type sdkPin struct {
	// was is the version that --write replaces.
	was     string
	updated []byte
	mode    os.FileMode
}

// checkSDKPin reads the SDK that the template requires. It is to be the release itself, tag: --write sets it.
func checkSDKPin(dir, tag string, write bool) (sdkPin, error) {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return sdkPin{}, refuse(ReasonPins, "%s cannot be read", templateGoMod)
	}
	defer tree.Close()
	info, err := tree.Lstat(templateGoMod)
	if err != nil || !info.Mode().IsRegular() {
		return sdkPin{}, refuse(ReasonPins, "%s is not there as a regular file", templateGoMod)
	}
	data, err := readBounded(tree, templateGoMod)
	if err != nil {
		return sdkPin{}, err
	}
	found := sdkRequire.FindAllSubmatch(data, -1)
	if len(found) != 1 {
		return sdkPin{}, refuse(ReasonPins, "%s does not require plugin-sdk exactly once", templateGoMod)
	}
	switch required := string(found[0][2]); {
	case required == tag:
		return sdkPin{}, nil
	case !write:
		return sdkPin{}, refuse(ReasonPins, "%s requires plugin-sdk %s and the release is %s"+runWrite,
			templateGoMod, required, tag)
	default:
		return sdkPin{was: required, updated: sdkRequire.ReplaceAll(data, []byte("${1}"+tag)), mode: info.Mode().Perm()}, nil
	}
}

// writeSDKPin puts the go.mod that requires the release in the place of the old one.
func writeSDKPin(dir string, pin sdkPin) error {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer tree.Close()
	return replaceFile(tree, templateGoMod, pin.updated, pin.mode)
}
