package pack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing/fstest"

	"golang.org/x/mod/semver"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The files of dist/contract of @omniviewdev/runtime, beside index.json and snapshots/.
const (
	appFile      = "app.json"
	appSDKDir    = "sdk/pkg/contract"
	maxAppBytes  = 64 << 10
	indexName    = "index.json"
	snapshotsDir = "snapshots"
)

// comparesAsForm is the release that an app compares itself as with a plugin's min_ide_version.
var comparesAsForm = regexp.MustCompile(`^(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})$`)

// unreleased is what a build from before packages named themselves calls itself.
const unreleased = "dev"

// ErrOtherBuild is a package whose contract is of a build that calls itself by another version.
var ErrOtherBuild = errors.New("pack: the package holds the contract of another build")

// App is the contract of one build of Omniview, as the folder dist/contract of its @omniviewdev/runtime package holds
// it, read whole. A package from before it said which app it is holds the app's own index alone.
type App struct {
	// ComparesAs is the release that the app compares itself as with min_ide_version; empty when the package does not
	// say.
	ComparesAs string
	// Release is the version of the package that the folder is of, once Of was told: it names the build in a report.
	Release string
	// WithSDK is whether the package holds the index of the SDK that the app is built with.
	WithSDK bool

	index contract.Index
	// snapshots are the files of the detail of the surfaces, the app's and its SDK's.
	snapshots fstest.MapFS
	// said is what app.json calls the build.
	said string
}

// ReadApp reads the folder dist/contract of a runtime package. An error says that nothing of it is to be believed.
func ReadApp(dir string) (*App, error) {
	app := &App{snapshots: readSnapshots(
		filepath.Join(dir, snapshotsDir), filepath.Join(dir, filepath.FromSlash(appSDKDir), snapshotsDir))}
	said, err := readFile(dir, appFile, maxAppBytes)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var held struct {
			Version    string `json:"version"`
			ComparesAs string `json:"comparesAs"`
		}
		if err = json.Unmarshal(said, &held); err != nil || !comparesAsForm.MatchString(held.ComparesAs) {
			return nil, errors.New("pack: app.json does not say which release the app is")
		}
		app.said, app.ComparesAs, app.WithSDK = held.Version, held.ComparesAs, true
	}
	if app.WithSDK {
		app.index, err = hostIndex(dir, filepath.Join(dir, "sdk"))
		return app, err
	}
	app.index, err = readIndex(dir, indexName, hostOwner)
	return app, err
}

// readSnapshots reads the snapshot files of the folders, within what a check reads of one folder. The first that has a
// name gives it. One that cannot be read is left out: what it would tell of is then not verified, and never passed.
func readSnapshots(dirs ...string) fstest.MapFS {
	held := fstest.MapFS{}
	left := contract.MaxFolderBytes
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if _, twice := held[name]; twice || !strings.HasSuffix(name, ".json") || !entry.Type().IsRegular() {
				continue
			}
			if data, readErr := readFile(dir, name, min(contract.MaxSnapshotBytes, left)); readErr == nil {
				left -= len(data)
				held[name] = &fstest.MapFile{Data: data, Mode: fileMode}
			}
		}
	}
	return held
}

// Of says that the folder is of the package of that version, which then names the build in a report. It refuses a
// contract that is not to be believed: a surface of an index that is not one, or a build that calls itself by another
// version than the package (ErrOtherBuild).
func (a *App) Of(version string) error {
	if err := contract.ValidateIndex(a.index); err != nil {
		return fmt.Errorf("pack: %w", err)
	}
	for _, said := range []string{a.index.Build.Version, a.said} {
		if said != "" && said != unreleased && said != version {
			return ErrOtherBuild
		}
	}
	a.Release = version
	return nil
}

// Compare says what of the facts of a plugin the app offers. minimum is the plugin's min_ide_version; an app that is
// older refuses the plugin. notCompared names what the plugin uses that the app says nothing about.
func (a *App) Compare(subject contract.Plugin, document []byte, minimum string) (
	contract.VerifyReport, []string, error,
) {
	facts, parsed := contract.ParseFacts(document)
	if parsed != nil {
		// No facts, or none that can be read: the check says which.
		report := a.named(contract.CheckDocument(subject, document, a.index))
		return a.tooOld(report, minimum), nil, nil //nolint:nilerr // The report says what was not read.
	}
	notCompared := []string{}
	if !a.WithSDK {
		facts.Uses = slices.DeleteFunc(facts.Uses, func(use contract.Use) bool {
			if strings.HasPrefix(use.Surface, hostOwner+"/") {
				return false
			}
			notCompared = append(notCompared, use.Surface)
			return true
		})
	}
	report := a.named(contract.CheckWithFolder(facts, a.index, a.snapshots))
	if report.Verdict == contract.VerifyUnverified {
		notCompared = append(notCompared, "items with no snapshot")
	}
	if minimum != "" && a.ComparesAs == "" {
		notCompared = append(notCompared, "min_ide_version "+minimum)
	}
	// What was not looked at is not said to fit. What does not fit stays so.
	if len(notCompared) > 0 && report.Fit == contract.FitFits {
		report.Fit = contract.FitUnknown
	}
	return a.tooOld(report, minimum), notCompared, nil
}

// named gives the report the name of the build: a package from before it named its SDK says "dev".
func (a *App) named(report contract.VerifyReport) contract.VerifyReport {
	if a.Release != "" {
		report.Target.Version = a.Release
	}
	return report
}

// tooOld adds that the app is older than the plugin asks for, when it is.
func (a *App) tooOld(report contract.VerifyReport, minimum string) contract.VerifyReport {
	if !a.Older(minimum) {
		return report
	}
	report = report.Add(contract.AppTooOld(minimum, a.ComparesAs))
	report.Fit = contract.FitTooNew
	return report
}

// Older is whether the app is known to be older than the release minimum, so that it would refuse a plugin that asks
// for it.
func (a *App) Older(minimum string) bool {
	return comparesAsForm.MatchString(minimum) && a.ComparesAs != "" &&
		semver.Compare("v"+a.ComparesAs, "v"+minimum) < 0
}
