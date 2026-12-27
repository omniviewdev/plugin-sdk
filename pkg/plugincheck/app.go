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
)

var (
	// tagForm is a name that npm knows as a tag, and that no path, URL or range looks like.
	tagForm = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,127}$`)
	// npmCode is the name npm gives a failure, such as E404 or ENOTFOUND. Nothing else of what it writes is shown: it
	// can hold the address of a registry with its password.
	npmCode = regexp.MustCompile(`(?m)^npm (?:error|ERR!) code (E[A-Z0-9_]{1,40})\b`)
)

// exactVersion is whether spec is one version, which never changes.
func exactVersion(spec string) bool { return semver.Canonical("v"+spec) == "v"+spec }

// CheckAppSpec refuses what is neither a version of @omniviewdev/runtime nor a tag of it.
func CheckAppSpec(spec string) error {
	if exactVersion(spec) || tagForm.MatchString(spec) {
		return nil
	}
	return fmt.Errorf("%q is no version of %s, such as 0.37.0, and no tag, such as nightly", spec, runtimeName)
}

// FetchedApp is a build of Omniview, as npm gave its runtime package or as the cache held it.
type FetchedApp struct {
	*pack.App
	// Version is that of the package, and From "npm" or "cache".
	Version, From string
	remove        string
}

// Name is the package with its version.
func (f *FetchedApp) Name() string { return runtimeName + "@" + f.Version }

// Close removes what was not kept.
func (f *FetchedApp) Close() error {
	if f.remove == "" {
		return nil
	}
	return os.RemoveAll(f.remove)
}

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
	if app := cachedApp(spec, opts.CacheDir); app != nil {
		return app, nil
	}
	kept := appsDir(opts.CacheDir)
	if kept != "" && os.MkdirAll(kept, folderMode) != nil {
		kept = ""
	}
	if kept != "" && exactVersion(spec) {
		// What is there and cannot be read is fetched anew.
		if err := os.RemoveAll(filepath.Join(kept, spec)); err != nil {
			kept = ""
		}
	}
	// Beside the cache, so that what is read whole can be moved into it in one step.
	var work string
	var err error
	if kept != "" {
		work, err = os.MkdirTemp(kept, ".tmp-*")
	}
	if kept == "" || err != nil {
		kept = ""
		if work, err = os.MkdirTemp("", "ov-app-*"); err != nil {
			return nil, err
		}
	}
	app, err := unpackApp(ctx, work, spec, opts.Timeout)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(work))
	}
	app.remove = work
	if kept == "" {
		return app, nil
	}
	// Another run may have kept the same version in the meantime: then this one reads its own.
	held := filepath.Join(kept, app.Version)
	if os.Rename(filepath.Join(work, "contract"), held) == nil {
		if app.App, err = pack.ReadApp(held); err != nil {
			return nil, errors.Join(err, os.RemoveAll(work))
		}
		app.Release = app.Version
		app.remove = ""
		return app, os.RemoveAll(work)
	}
	return app, nil
}

// cachedApp is the app of the version spec as it is kept, or nil. It writes nothing and starts nothing.
func cachedApp(spec, cacheDir string) *FetchedApp {
	kept := appsDir(cacheDir)
	if kept == "" || !exactVersion(spec) {
		return nil
	}
	app, err := pack.ReadApp(filepath.Join(kept, spec))
	if err != nil {
		return nil
	}
	app.Release = spec
	return &FetchedApp{App: app, Version: spec, From: "cache"}
}

// appsDir is the folder that holds a folder for each version; empty when there can be none.
func appsDir(dir string) string {
	if dir == "" {
		user, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(user, "omniview", "ov")
	}
	return filepath.Join(dir, "apps")
}

// unpackApp has npm put the package of spec into work, and takes its contract out of it into work/contract.
func unpackApp(ctx context.Context, work, spec string, timeout time.Duration) (*FetchedApp, error) {
	packed := filepath.Join(work, "pack")
	if err := os.Mkdir(packed, folderMode); err != nil {
		return nil, err
	}
	if err := npmPack(ctx, packed, spec, timeout); err != nil {
		return nil, err
	}
	tarballs, err := filepath.Glob(filepath.Join(packed, "*.tgz"))
	if err != nil || len(tarballs) != 1 {
		return nil, errors.New("npm pack wrote no package")
	}
	contractDir := filepath.Join(work, "contract")
	if err = os.Mkdir(contractDir, folderMode); err != nil {
		return nil, err
	}
	version, err := extract(tarballs[0], contractDir)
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
	if err != nil {
		return nil, errors.New("the contract of version " + version + " cannot be read")
	}
	app.Release = version
	return &FetchedApp{App: app, Version: version, From: "npm"}, nil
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
	// --prefer-online: a tag that has moved is seen.
	cmd := exec.CommandContext(ctx, program, "pack", runtimeName+"@"+spec, "--pack-destination=.",
		"--ignore-scripts", "--prefer-online", "--fetch-retries=1", "--workspaces=false", "--loglevel=error")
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

// extract writes the files of dist/contract of the tarball into dir, and gives the version of the package. Nothing is
// written outside dir, and nothing but plain files: a package that holds anything else there is refused whole.
func extract(tarball, dir string) (string, error) {
	unreadable := errors.New("the package cannot be read")
	file, err := os.Open(tarball)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if info, statErr := file.Stat(); statErr != nil || info.Size() > maxTarball {
		return "", errors.New("the package is larger than a runtime package is")
	}
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return "", unreadable
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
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
			return packageVersion(manifest)
		case nextErr != nil:
			return "", unreadable
		}
		if header.Name == "package/package.json" && header.Typeflag == tar.TypeReg {
			if manifest, err = io.ReadAll(io.LimitReader(entries, maxAppManifest)); err != nil {
				return "", unreadable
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

// takeEntry writes the entry of the tarball into root, if it is of the contract, and says how much of the room it took.
func takeEntry(root *os.Root, header *tar.Header, from io.Reader, room int64) (int64, error) {
	name, inside := strings.CutPrefix(header.Name, contractPrefix)
	if !inside || header.Typeflag == tar.TypeDir {
		return 0, nil
	}
	if err := admitEntry(name, header, room); err != nil {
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
		if err := root.MkdirAll(folder, folderMode); err != nil {
			return err
		}
	}
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if errors.Is(err, fs.ErrExist) {
		return errors.New("the package holds a file twice")
	}
	if err != nil {
		return err
	}
	_, err = io.Copy(out, from)
	if err = errors.Join(err, out.Close()); errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("the package cannot be read")
	}
	return err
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
// no connection: it takes the release of min_ide_version, which is what the plugin says it runs on, when that is kept,
// else the app of the installed runtime.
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
	return errors.Join(err, app.Close())
}

// compareOwn compares with the app that the plugin itself points at, with what is on the disk. None of it was asked
// for, so what is not there stops nothing.
func (c *checker) compareOwn() outcome {
	minimum := c.meta.MinIDEVersion
	if minimum != "" {
		if kept := cachedApp(minimum, c.opts.CacheDir); kept != nil {
			if _, err := c.compare(kept.App, kept.Name(), kept.From, minimum, false); err == nil {
				return ran
			}
		}
	}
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
		c.targets[target].NotCompared = append(c.targets[target].NotCompared, "min_ide_version "+minimum)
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
	if err != nil {
		return "", nil, false, err
	}
	return oneLine(installed.Version), app, true, nil
}
