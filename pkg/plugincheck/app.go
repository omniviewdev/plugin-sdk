package plugincheck

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/omniviewdev/plugin-sdk/internal/childproc"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

const (
	// runtimeName is the package that carries the contract of the app build that it was published with.
	runtimeName = "@omniviewdev/runtime"
	// contractPrefix is where its tarball holds that contract.
	contractPrefix = "package/dist/contract/"

	// What a package may hold: far above what one does, and far below what would hurt.
	maxTarball     = 64 << 20
	maxUnpacked    = 512 << 20
	maxContract    = 64 << 20
	maxEntry       = 16 << 20
	maxEntries     = 4096
	maxNPMMessage  = 64 << 10
	maxAppManifest = 1 << 20
	// The cache is the user's own.
	folderMode, fileMode = 0o700, 0o600

	// askedTimeout is how long npm has.
	askedTimeout = 2 * time.Minute
	// workPrefix starts the name of the folder that a fetch works in, which is left over after leftOverAge.
	workPrefix  = ".tmp-"
	leftOverAge = 24 * time.Hour
)

var (
	// tagForm is a name that npm knows as a tag, and that no path, URL or range looks like.
	tagForm = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,127}$`)
	// rangeForm is what npm reads as a range of versions, of which it gives the newest, and not as a tag.
	rangeForm = regexp.MustCompile(`^(?:[vV](?:\d+|[xX])|[xX])(?:\.(?:\d+|[xX*])(?:\.(?:\d+|[xX*])[0-9A-Za-z.+-]*)?)?$`)
	// contractFile is what a contract is made of. Nothing else that a package holds there is written.
	contractFile = regexp.MustCompile(`^(?:app\.json|(?:sdk/pkg/contract/)?(?:index\.json|` +
		`snapshots/[A-Za-z0-9_@.-]{1,128}\.json))$`)
	// npmCode is the name npm gives a failure, such as E404 or ENOTFOUND. Nothing else of what it writes is shown: it
	// can hold the address of a registry with its password.
	npmCode = regexp.MustCompile(`(?m)^npm (?:error|ERR!) code (E[A-Z0-9_]{1,40})\b`)
)

// exactVersion is whether spec is one version, which never changes.
func exactVersion(spec string) bool { return semver.Canonical("v"+spec) == "v"+spec }

// CheckAppSpec refuses what is neither a version of @omniviewdev/runtime nor a tag of it.
func CheckAppSpec(spec string) error {
	if exactVersion(spec) || tagForm.MatchString(spec) && !rangeForm.MatchString(spec) {
		return nil
	}
	return fmt.Errorf("%q is no version of %s, such as 0.37.0, and no tag, such as nightly", spec, runtimeName)
}

// FetchedApp is a build of Omniview, as npm gave its runtime package or as the cache held it.
type FetchedApp struct {
	*pack.App
	// Version is that of the package, and From "npm" or "cache".
	Version, From string
}

// Name is the package with its version.
func (f *FetchedApp) Name() string { return runtimeName + "@" + f.Version }

// FetchOptions say how an app is fetched.
type FetchOptions struct {
	// CacheDir is where the contracts of app builds are kept; empty is the user's cache folder.
	CacheDir string
	// Timeout is how long npm has; zero is two minutes.
	Timeout time.Duration
}

// FetchApp gives the contract of the app build of spec, a version of @omniviewdev/runtime or a tag of it, with npm
// pack: ov itself opens no connection. A version is fetched once and kept; a tag is asked for each time. An error says
// that nothing is known of the app.
func FetchApp(ctx context.Context, spec string, opts FetchOptions) (*FetchedApp, error) {
	if err := CheckAppSpec(spec); err != nil {
		return nil, err
	}
	app, err := fetchApp(ctx, spec, opts)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: %w", runtimeName, spec, err)
	}
	return app, nil
}

func fetchApp(ctx context.Context, spec string, opts FetchOptions) (*FetchedApp, error) {
	kept := appCache(opts.CacheDir)
	if kept != "" && exactVersion(spec) {
		if app := readKept(filepath.Join(kept, spec), spec); app != nil {
			return &FetchedApp{App: app, Version: spec, From: "cache"}, nil
		}
	}
	// Beside the cache, so that what is read whole can be moved into it in one step.
	var work string
	var err error
	if kept != "" {
		sweep(kept)
		work, err = os.MkdirTemp(kept, workPrefix+"*")
	}
	if kept == "" || err != nil {
		kept = ""
		if work, err = os.MkdirTemp("", "ov-app-*"); err != nil {
			return nil, err
		}
	}
	app, err := unpackApp(ctx, work, spec, opts.Timeout)
	if err == nil && kept != "" {
		keep(filepath.Join(work, "contract"), filepath.Join(kept, app.Version), app.Version)
	}
	// All of the app is read by now: what is left of the fetch is not worth failing it for.
	_ = os.RemoveAll(work)
	return app, err
}

// keep moves the contract at from to held, for later runs. A copy that another run kept in the meantime is left there:
// only one that cannot be read makes way. No run reads a kept copy after it has opened it.
func keep(from, held, version string) {
	if os.Rename(from, held) != nil && readKept(held, version) == nil && os.RemoveAll(held) == nil {
		// A copy that cannot be kept is fetched again the next time.
		_ = os.Rename(from, held)
	}
}

// readKept is the kept contract of the version, or nil when there is none that can be believed.
func readKept(dir, version string) *pack.App {
	app, err := pack.ReadApp(dir)
	if err != nil || app.Of(version) != nil {
		return nil
	}
	return app
}

// sweep removes the work folders that runs which were killed left a day ago or more.
func sweep(kept string) {
	entries, err := os.ReadDir(kept)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if info, infoErr := entry.Info(); infoErr == nil && strings.HasPrefix(entry.Name(), workPrefix) &&
			time.Since(info.ModTime()) > leftOverAge {
			_ = os.RemoveAll(filepath.Join(kept, entry.Name()))
		}
	}
}

// appCache is the folder that holds a folder for each version; empty when there can be none.
func appCache(dir string) string {
	if dir == "" {
		user, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(user, "omniview", "ov")
	}
	dir = filepath.Join(dir, "apps")
	if os.MkdirAll(dir, folderMode) != nil {
		return ""
	}
	return dir
}

// unpackApp has npm put the package of spec into work, and takes its contract out of it into work/contract.
func unpackApp(ctx context.Context, work, spec string, timeout time.Duration) (*FetchedApp, error) {
	packed := filepath.Join(work, "pack")
	if err := os.Mkdir(packed, folderMode); err != nil {
		return nil, err
	}
	// A project of its own: npm looks for none above, whose settings could choose the registry.
	if err := os.WriteFile(filepath.Join(packed, "package.json"), []byte(`{"private":true}`), fileMode); err != nil {
		return nil, err
	}
	if err := npmPack(ctx, packed, spec, timeout); err != nil {
		return nil, err
	}
	tarball, err := tarballIn(packed)
	if err != nil {
		return nil, err
	}
	contractDir := filepath.Join(work, "contract")
	if err = os.Mkdir(contractDir, folderMode); err != nil {
		return nil, err
	}
	version, err := extract(tarball, contractDir)
	if err != nil {
		return nil, err
	}
	if !exactVersion(version) || exactVersion(spec) && version != spec {
		return nil, errors.New("what npm gave is not the version that was asked for")
	}
	if _, err = os.Stat(filepath.Join(contractDir, "index.json")); err != nil {
		return nil, errors.New("version " + version + " holds no contract index (releases up to 0.36.0 carry none)")
	}
	app, err := pack.ReadApp(contractDir)
	if err == nil {
		err = app.Of(version)
	}
	switch {
	case errors.Is(err, pack.ErrOtherBuild):
		return nil, errors.New("version " + version + " holds the contract of another build")
	case err != nil:
		return nil, errors.New("the contract of version " + version + " cannot be read")
	}
	return &FetchedApp{App: app, Version: version, From: "npm"}, nil
}

// tarballIn is the one package that npm wrote into dir.
func tarballIn(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var found []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tgz") {
			found = append(found, filepath.Join(dir, entry.Name()))
		}
	}
	if len(found) != 1 {
		return "", errors.New("npm pack wrote no package")
	}
	return found[0], nil
}

// npmPack runs npm pack in dir, with nothing on its command line but the checked spec.
func npmPack(ctx context.Context, dir, spec string, timeout time.Duration) error {
	program, err := exec.LookPath("npm")
	if err != nil {
		return errors.New("npm was not found (it comes with Node: https://nodejs.org)")
	}
	if timeout <= 0 {
		timeout = askedTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	said := &childproc.Tail{Limit: maxNPMMessage}
	// A cache of this fetch alone: with the user's, npm answers from what was there when the registry is not reached,
	// and a tag that has moved is not seen.
	cmd := exec.CommandContext(ctx, program, "pack", runtimeName+"@"+spec, "--pack-destination=.",
		"--cache=../npm-cache", "--ignore-scripts", "--fetch-retries=1", "--workspaces=false", "--loglevel=error")
	cmd.Dir, cmd.Stderr, cmd.WaitDelay = dir, said, pipeWait
	err = childproc.Run(cmd)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("npm did not end within %s", timeout)
	case ctx.Err() != nil:
		return ctx.Err()
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
		return nil
	}
	if code := npmCode.FindSubmatch(said.Bytes()); code != nil {
		return fmt.Errorf("npm could not get it (%s)", code[1])
	}
	return errors.New("npm could not get it")
}

// What is said of a package that fails here. The system's own words for a failure to write name the package's file.
var (
	errUnpack            = errors.New("the package cannot be unpacked")
	errUnreadablePackage = errors.New("the package cannot be read")
)

// extract writes the files of dist/contract of the tarball into dir, and gives the version of the package. Nothing is
// written outside dir, and nothing but plain files: a package that holds anything else there is refused whole.
func extract(tarball, dir string) (string, error) {
	file, err := os.Open(tarball)
	if err != nil {
		return "", errUnpack
	}
	defer file.Close()
	if info, statErr := file.Stat(); statErr != nil || info.Size() > maxTarball {
		return "", errors.New("the package is larger than a runtime package is")
	}
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return "", errUnreadablePackage
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", errUnpack
	}
	defer root.Close()
	stream := &io.LimitedReader{R: unzipped, N: maxUnpacked}
	entries := tar.NewReader(stream)
	var manifest []byte
	var total int64
	for count := 0; ; count++ {
		header, nextErr := entries.Next()
		switch {
		case stream.N <= 0 || count > maxEntries:
			return "", errors.New("the package is larger than a runtime package is")
		case errors.Is(nextErr, io.EOF):
			return versionOfWhole(stream, manifest)
		case nextErr != nil:
			return "", errUnreadablePackage
		}
		if header.Name == "package/package.json" && header.Typeflag == tar.TypeReg {
			if manifest, err = readManifest(header, entries); err != nil {
				return "", err
			}
			continue
		}
		size, taken := takeEntry(root, header, entries, maxContract-total)
		if taken != nil {
			return "", taken
		}
		total += size
	}
}

// versionOfWhole is the version of a package whose tar has ended. The tar may end before the stream around it: the end
// and the checksum of that are what say the package is whole.
func versionOfWhole(stream *io.LimitedReader, manifest []byte) (string, error) {
	if _, err := io.Copy(io.Discard, stream); err != nil || stream.N <= 0 {
		return "", errUnreadablePackage
	}
	return packageVersion(manifest)
}

// readManifest is the whole package.json, never its start alone.
func readManifest(header *tar.Header, from io.Reader) ([]byte, error) {
	if header.Size > maxAppManifest {
		return nil, errors.New("the package.json of the package is larger than one is")
	}
	manifest, err := io.ReadAll(from)
	if err != nil {
		return nil, errUnreadablePackage
	}
	return manifest, nil
}

// takeEntry writes the entry of the tarball into root, if it is of the contract, and says how much of the room it took.
func takeEntry(root *os.Root, header *tar.Header, from io.Reader, room int64) (int64, error) {
	name, inside := strings.CutPrefix(header.Name, contractPrefix)
	if !inside || header.Typeflag == tar.TypeDir {
		return 0, nil
	}
	if err := admitEntry(name, header, room); err != nil || !contractFile.MatchString(name) {
		return 0, err
	}
	return header.Size, writeEntry(root, name, from)
}

// admitEntry refuses an entry of the contract that is not to be written.
func admitEntry(name string, header *tar.Header, room int64) error {
	switch {
	case !fs.ValidPath(name) || strings.ContainsAny(name, `\:`):
		return errors.New("the package holds a path that leads out of its contract")
	case header.Typeflag != tar.TypeReg:
		return errors.New("the package holds an entry that is not a plain file")
	case header.Size > min(maxEntry, room):
		return errors.New("the package holds a contract that is larger than one is")
	}
	return nil
}

func writeEntry(root *os.Root, name string, from io.Reader) error {
	if folder := path.Dir(name); folder != "." {
		if root.MkdirAll(folder, folderMode) != nil {
			return errUnpack
		}
	}
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if errors.Is(err, fs.ErrExist) {
		return errors.New("the package holds a file twice")
	}
	if err != nil {
		return errUnpack
	}
	_, err = io.Copy(out, from)
	switch err = errors.Join(err, out.Close()); {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errUnreadablePackage
	case err != nil:
		return errUnpack
	}
	return nil
}

// packageVersion is the version in the package.json of the runtime.
func packageVersion(manifest []byte) (string, error) {
	var held struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(manifest, &held) != nil || held.Name != runtimeName {
		return "", errors.New("what npm gave is not " + runtimeName)
	}
	return held.Version, nil
}

// checkContract compares what the plugin uses of the app with the app builds that were asked for. With none, it opens
// no connection and reads no cache: it compares with the app of the installed runtime.
func (c *checker) checkContract(ctx context.Context) outcome {
	if c.facts == nil {
		return notRun("there is no archive")
	}
	if _, err := contract.ParseFacts(c.facts); err != nil {
		return notRun("the archive holds no facts that can be read")
	}
	if len(c.opts.Apps) > 0 {
		return c.compareAsked(ctx)
	}
	return c.compareOwn()
}

// compareAsked compares with each app of Options.Apps. One that nothing is known of is a stage that could not run.
func (c *checker) compareAsked(ctx context.Context) outcome {
	asked := slices.Compact(slices.Sorted(slices.Values(c.opts.Apps)))
	var unknown []string
	for _, spec := range asked {
		if err := c.compareFetched(ctx, spec, len(asked) > 1); err != nil {
			unknown = append(unknown, err.Error())
		}
	}
	if len(unknown) > 0 {
		return couldNot("not known: " + strings.Join(unknown, "; "))
	}
	return ran
}

func (c *checker) compareFetched(ctx context.Context, spec string, named bool) error {
	app, err := FetchApp(ctx, spec, FetchOptions{CacheDir: c.opts.CacheDir, Timeout: min(askedTimeout, c.opts.timeout())})
	if err != nil {
		return err
	}
	_, err = c.compare(app.App, app.Name(), app.From, c.meta.MinIDEVersion, named)
	return err
}

// compareOwn compares with the app of the installed runtime, which is in the plugin's folder. None of it was asked for,
// so what is not there stops nothing.
func (c *checker) compareOwn() outcome {
	minimum := c.meta.MinIDEVersion
	version, app, found, err := c.installedApp()
	switch {
	case err != nil:
		return couldNot("the contract index in " + runtimePackage + " cannot be read: " + reason(err))
	case !found && minimum == "":
		c.notCompared("No app was compared: ui/node_modules holds no @omniviewdev/runtime with a contract index.")
		return notRun("no app to compare with")
	case !found:
		c.notComparedWith(minimum)
		return notRun("no app to compare with")
	case app.Older(minimum):
		// An app that the plugin says it does not run on says nothing about it.
		c.notComparedWith(minimum)
		return notRun("the app of the installed runtime is older than min_ide_version " + minimum)
	}
	target, err := c.compare(app, runtimeName+"@"+version, "ui/node_modules", "", false)
	if err != nil {
		return couldNot("the contract index in " + runtimePackage + " cannot be read: " + reason(err))
	}
	if minimum != "" {
		held := &c.targets[target]
		held.NotCompared = append(held.NotCompared, "min_ide_version "+minimum)
		if held.Fit == contract.FitFits {
			held.Fit = contract.FitUnknown
		}
		c.notComparedWith(minimum)
	}
	return ran
}

// notComparedWith says that the release of min_ide_version was not looked at, and how to.
func (c *checker) notComparedWith(minimum string) {
	c.notCompared("Not compared with " + minimum + ", the min_ide_version; run with --app " + minimum + ".")
}

func (c *checker) notCompared(message string) {
	c.report(StageContract, contract.RuleNoHost, contract.SeverityInfo, "", 0, message)
}

// compare adds what the app lacks of the plugin, and the app as a target, whose place among the targets it gives.
func (c *checker) compare(app *pack.App, name, from, minimum string, named bool) (int, error) {
	report, notCompared, err := app.Compare(contract.Plugin{ID: c.meta.ID, Version: c.meta.Version}, c.facts, minimum)
	if err != nil {
		return 0, err
	}
	name = oneLine(name)
	for _, f := range report.Findings {
		message, file, line := f.Message, "", 0
		if f.Surface != "" {
			message += " (" + strings.TrimSpace(f.Surface+" "+f.Item) + ")"
		}
		if f.Rule == contract.RuleAppTooOld {
			file, line = manifestName, lineOf(c.manifest, "min_ide_version")
		}
		if named {
			message = name + ": " + message
		}
		c.report(StageContract, f.Rule, f.Severity, file, line, message)
	}
	c.targets = append(c.targets, Target{App: name, From: from, Fit: report.Fit, NotCompared: notCompared})
	return len(c.targets) - 1, nil
}

// installedApp is the app build that the installed runtime was published with, if it says one.
func (c *checker) installedApp() (string, *pack.App, bool, error) {
	manifest, err := c.read(runtimePackage+"/package.json", maxText)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, false, nil
	}
	var installed struct {
		Version string `json:"version"`
	}
	if err == nil {
		err = json.Unmarshal(manifest, &installed)
	}
	if err != nil {
		return "", nil, false, err
	}
	dir := filepath.Join(c.dir, filepath.FromSlash(runtimePackage), "dist", "contract")
	if _, err = os.Stat(filepath.Join(dir, "index.json")); errors.Is(err, fs.ErrNotExist) {
		// Runtimes up to 0.36 carry none.
		return "", nil, false, nil
	}
	app, err := pack.ReadApp(dir)
	if err == nil {
		err = app.Of(oneLine(installed.Version))
	}
	if err != nil {
		return "", nil, false, err
	}
	return app.Release, app, true, nil
}
