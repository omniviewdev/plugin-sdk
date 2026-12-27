package plugincheck

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

const sdkModule = "github.com/omniviewdev/plugin-sdk"

// omniviewPackages are released together: a plugin uses one version of all of them.
//
//nolint:gochecknoglobals // A fixed list.
var omniviewPackages = []string{"@omniviewdev/kit", "@omniviewdev/runtime", "@omniviewdev/vite-plugin"}

// packageJSON is what a check reads of ui/package.json.
type packageJSON struct {
	Version string            `json:"version"`
	Scripts map[string]string `json:"scripts"`
}

// uiPackage reads ui/package.json; absent is nil with no finding.
func (c *checker) uiPackage(stage string) (*packageJSON, []byte) {
	if !c.exists("ui/package.json") {
		return nil, nil
	}
	data, err := c.read("ui/package.json", maxText)
	var found packageJSON
	if err == nil {
		err = json.Unmarshal(data, &found)
	}
	if err != nil {
		c.fail(stage, RuleUIBuild, "ui/package.json", 0, "package.json cannot be read: "+reason(err))
		return nil, nil
	}
	return &found, data
}

// omniviewVersions are the versions that package.json has the plugin built with, and the first package that has another
// than one before it. A peer range says what a package works with, not what is used, so it is not looked at.
func omniviewVersions(data []byte) ([]string, string) {
	var groups map[string]json.RawMessage
	// The file was read as JSON already; a group that is no list of names is pnpm's to refuse.
	_ = json.Unmarshal(data, &groups)
	var used []map[string]string
	for _, name := range []string{"dependencies", "devDependencies"} {
		var group map[string]string
		if json.Unmarshal(groups[name], &group) == nil {
			used = append(used, group)
		}
	}
	var versions []string
	differing := ""
	for _, name := range omniviewPackages {
		for _, group := range used {
			version, ok := group[name]
			if !ok {
				continue
			}
			if len(versions) > 0 && !slices.Contains(versions, version) && differing == "" {
				differing = name
			}
			versions = append(versions, version)
		}
	}
	return versions, differing
}

// lineOf is the first line of data that holds text, or 0.
func lineOf(data []byte, text string) int {
	i := strings.Index(string(data), text)
	if i < 0 {
		return 0
	}
	return strings.Count(string(data[:i]), "\n") + 1
}

// checkVersions reads files only: the fork lines of go.mod, the three packages, the lockfile and the version.
func (c *checker) checkVersions() outcome {
	c.checkReplaces()
	manifest, data := c.uiPackage(StageVersions)
	if manifest == nil {
		return ran
	}
	versions, differing := omniviewVersions(data)
	if differing != "" {
		slices.Sort(versions)
		c.fail(StageVersions, RuleUIVersions, "ui/package.json", lineOf(data, `"`+differing+`"`),
			"The @omniviewdev packages are not one version: "+strings.Join(slices.Compact(versions), ", ")+".")
	}
	if !c.locked() {
		c.fail(StageVersions, RuleUILock, "ui/pnpm-lock.yaml", 0,
			"There is no lockfile, so an install is not the same twice.")
	}
	if manifest.Version != "" && c.meta != nil && c.meta.Version != "" && manifest.Version != c.meta.Version {
		c.report(StageVersions, RuleVersionMismatch, contract.SeverityWarning, "ui/package.json",
			lineOf(data, `"version"`),
			"package.json says "+manifest.Version+" and plugin.yaml says "+c.meta.Version+".")
	}
	return ran
}

// checkReplaces compares the replace lines of go.mod with those of the SDK it uses: Go does not inherit them.
func (c *checker) checkReplaces() {
	data, err := c.read("go.mod", maxText)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return // No Go module.
	case err != nil:
		c.fail(StageVersions, RuleGoReplace, "go.mod", 0, "go.mod cannot be read: "+reason(err))
		return
	}
	own, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		c.fail(StageVersions, RuleGoReplace, "go.mod", 0, "go.mod cannot be read: "+c.relative(err.Error()))
		return
	}
	sdk := slices.IndexFunc(own.Require, func(r *modfile.Require) bool { return r.Mod.Path == sdkModule })
	if sdk < 0 {
		return
	}
	version := own.Require[sdk].Mod.Version
	theirs, found := c.sdkGoMod(own, version)
	if !found {
		c.report(StageVersions, RuleGoReplace, contract.SeverityInfo, "go.mod", 0,
			"The replace lines were not compared: the go.mod of plugin-sdk "+version+
				" is not in the module cache (go mod download fetches it).")
		return
	}
	for _, want := range theirs.Replace {
		// A replace of a folder is the SDK's own business.
		if want.New.Version == "" {
			continue
		}
		required := slices.IndexFunc(own.Require, func(r *modfile.Require) bool { return r.Mod.Path == want.Old.Path })
		// A module that the build does not use needs no line.
		if required < 0 {
			continue
		}
		line := "replace " + want.Old.Path + " => " + want.New.Path + " " + want.New.Version
		at := replaceOf(own, want.Old.Path, own.Require[required].Mod.Version)
		switch {
		case at < 0:
			c.fail(StageVersions, RuleGoReplace, "go.mod", own.Require[required].Syntax.Start.Line,
				"The fork that plugin-sdk "+version+" needs is missing: "+line)
		case otherFork(own.Replace[at].New, want.New):
			c.fail(StageVersions, RuleGoReplace, "go.mod", own.Replace[at].Syntax.Start.Line,
				"Not the fork that plugin-sdk "+version+" needs: "+line)
		}
	}
}

// replaceOf is the index of the replace line that go applies to the module at that version, or -1: the one that names
// the version counts over the one for every version.
func replaceOf(own *modfile.File, path, version string) int {
	found := -1
	for i, r := range own.Replace {
		switch {
		case r.Old.Path != path:
		case r.Old.Version == version:
			return i
		case r.Old.Version == "":
			found = i
		}
	}
	return found
}

// otherFork is whether a replace line gives something other than the fork that the SDK needs, or an older one. A
// folder in its place, or a newer version of it, is the author's own choice.
func otherFork(own, want module.Version) bool {
	if own.Version == "" {
		return false
	}
	return own.Path != want.Path || semver.Compare(own.Version, want.Version) < 0
}

// sdkGoMod is the go.mod of the SDK that the plugin builds with: of the folder that replaces it, or of the module
// cache. Nothing is downloaded and no program runs.
func (c *checker) sdkGoMod(own *modfile.File, version string) (*modfile.File, bool) {
	path := sdkModule
	if at := replaceOf(own, sdkModule, version); at >= 0 {
		r := own.Replace[at]
		if r.New.Version == "" {
			folder := filepath.FromSlash(r.New.Path)
			if !filepath.IsAbs(folder) {
				folder = filepath.Join(c.dir, folder)
			}
			return parseGoMod(filepath.Join(folder, "go.mod"))
		}
		path, version = r.New.Path, r.New.Version
	}
	escaped, err := module.EscapePath(path)
	if err != nil {
		return nil, false
	}
	escapedVersion, err := module.EscapeVersion(version)
	if err != nil {
		return nil, false
	}
	cache := moduleCache()
	for _, file := range []string{
		filepath.Join(cache, "cache", "download", filepath.FromSlash(escaped), "@v", escapedVersion+".mod"),
		filepath.Join(cache, filepath.FromSlash(escaped)+"@"+escapedVersion, "go.mod"),
	} {
		if found, ok := parseGoMod(file); ok {
			return found, true
		}
	}
	return nil, false
}

func parseGoMod(path string) (*modfile.File, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxText {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	found, err := modfile.Parse(path, data, nil)
	return found, err == nil
}

// moduleCache is where the go command keeps modules, as far as it can be said without running it.
func moduleCache() string {
	if cache := os.Getenv("GOMODCACHE"); cache != "" {
		return cache
	}
	settings := map[string]string{}
	if config, err := os.UserConfigDir(); err == nil {
		file := os.Getenv("GOENV")
		if file == "" {
			file = filepath.Join(config, "go", "env")
		}
		// The file is the one that the go command itself reads.
		if data, readErr := os.ReadFile(file); readErr == nil { //nolint:gosec // The author's own environment names it.
			for line := range strings.Lines(string(data)) {
				if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
					settings[key], _ = unquoted(value)
				}
			}
		}
	}
	if cache := settings["GOMODCACHE"]; cache != "" {
		return cache
	}
	path := os.Getenv("GOPATH")
	if path == "" {
		path = settings["GOPATH"]
	}
	if list := filepath.SplitList(path); len(list) > 0 {
		return filepath.Join(list[0], "pkg", "mod")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "go", "pkg", "mod")
}

func unquoted(value string) (string, bool) {
	if strings.HasPrefix(value, "'") || strings.HasPrefix(value, `"`) {
		if text, err := strconv.Unquote(value); err == nil {
			return text, true
		}
		return strings.Trim(value, `'"`), true
	}
	return value, false
}
