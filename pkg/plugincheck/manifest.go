package plugincheck

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

const (
	manifestName = "plugin.yaml"
	// maxManifest and maxText bound what is read of a file of the plugin.
	maxManifest = 256 << 10
	maxText     = 16 << 20
)

// loaderLine is how the loader names a line in its sentence.
var loaderLine = regexp.MustCompile(`^(?:plugin\.yaml: )?line (\d+): `)

// read is a file of the plugin's folder, if it is a regular file of at most limit bytes.
func (c *checker) read(name string, limit int64) ([]byte, error) {
	return readRegular(filepath.Join(c.dir, filepath.FromSlash(name)), limit)
}

// readRegular reads a file of at most limit bytes.
func readRegular(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	// A pipe or a device would be waited on without end.
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = errors.New("larger than " + strconv.FormatInt(limit, 10) + " bytes")
	}
	return data, err
}

// exists is whether there is anything of that name. What cannot be looked at is there: reading it says why.
func (c *checker) exists(name string) bool {
	_, err := os.Stat(filepath.Join(c.dir, filepath.FromSlash(name)))
	// A file where a folder would be, such as a file named ui, holds nothing of that name either.
	return !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)
}

// checkManifest loads plugin.yaml as the app does, with the loader's own sentence and line, then the data files it
// names, and that a backend has a place to start.
func (c *checker) checkManifest() outcome {
	data, err := c.read(manifestName, maxManifest)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		c.fail(StageManifest, RuleManifest, manifestName, 0, "There is no plugin.yaml in this folder.")
		return ran
	case err != nil:
		c.fail(StageManifest, RuleManifest, manifestName, 0, "plugin.yaml cannot be read: "+reason(err))
		return ran
	}
	c.manifest = data
	var meta config.PluginMeta
	if err = meta.Load(bytes.NewReader(data)); err == nil {
		err = meta.Validate()
	}
	if err != nil {
		message, line := err.Error(), 0
		if at := loaderLine.FindStringSubmatch(message); at != nil {
			line, _ = strconv.Atoi(at[1])
			message = message[len(at[0]):]
		}
		c.fail(StageManifest, RuleManifest, manifestName, line, strings.TrimPrefix(message, "plugin.yaml: "))
		return ran
	}
	if meta.ID == "" {
		c.fail(StageManifest, RuleManifest, manifestName, 0, "The manifest has no id.")
		return ran
	}
	if meta.Version == "" {
		c.fail(StageManifest, RuleManifest, manifestName, 0, "The manifest has no version.")
	}
	c.meta = &meta
	if meta.HasBackendCapabilities() && !c.hasMain() {
		c.fail(StageManifest, RuleEntry, "pkg/main.go", 0,
			"The manifest declares a backend and pkg/ holds no main package.")
	}
	c.checkData(StageManifest)
	c.checkViews()
	c.checkOwners()
	return ran
}

// checkData runs the archive's own rules over the manifest and the data files.
func (c *checker) checkData(stage string) {
	warnings, err := pack.CheckDataWarnings(c.dir)
	for _, f := range warnings {
		c.forward(stage, f.Severity, f)
	}
	var refused *pack.InvalidError
	switch {
	case errors.As(err, &refused):
		for _, f := range refused.Findings {
			c.forward(stage, contract.SeverityError, f)
		}
	case err != nil:
		c.fail(stage, RuleManifest, "", 0, c.relative(err.Error()))
	}
}

// hasMain is whether pkg/ holds a main package, which is what the app builds. Only regular files of a bounded size are
// read: the folder may come from anyone.
func (c *checker) hasMain() bool {
	info, err := os.Stat(filepath.Join(c.dir, "pkg"))
	if err != nil || !info.IsDir() {
		return false
	}
	files, err := os.ReadDir(filepath.Join(c.dir, "pkg"))
	if err != nil {
		return false
	}
	for _, file := range files {
		if name := file.Name(); !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, readErr := c.read("pkg/"+file.Name(), maxText)
		if readErr != nil {
			continue
		}
		parsed, parseErr := parser.ParseFile(token.NewFileSet(), file.Name(), source, parser.PackageClauseOnly)
		if parseErr == nil && parsed.Name.Name == "main" {
			return true
		}
	}
	return false
}

// relative is text with the plugin's folder left out of its paths.
func (c *checker) relative(text string) string {
	for _, dir := range []string{c.dir, filepath.ToSlash(c.dir)} {
		text = strings.ReplaceAll(text, dir+string(filepath.Separator), "")
		text = strings.ReplaceAll(text, dir+"/", "")
	}
	if linked := resolved(c.dir); linked != c.dir {
		text = strings.ReplaceAll(text, linked+string(filepath.Separator), "")
	}
	return text
}

// path is a path that a program named, seen from base, as a slash path of the plugin's folder.
func (c *checker) path(base, name string) string {
	name = filepath.FromSlash(name)
	if !filepath.IsAbs(name) {
		name = filepath.Join(base, name)
	}
	for _, root := range []string{c.dir, resolved(c.dir)} {
		for _, file := range []string{name, resolved(name)} {
			if rel, err := filepath.Rel(root, file); err == nil && filepath.IsLocal(rel) {
				return filepath.ToSlash(rel)
			}
		}
	}
	return filepath.ToSlash(name)
}

// resolved is path with its links resolved, or path itself.
func resolved(path string) string {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}
	return path
}

// reason is an error without the path that the system puts in it.
func reason(err error) string {
	var path *fs.PathError
	if errors.As(err, &path) {
		return path.Err.Error()
	}
	return err.Error()
}
