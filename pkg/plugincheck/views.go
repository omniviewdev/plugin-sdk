package plugincheck

import (
	"cmp"
	"io/fs"
	"iter"
	"os"
	"path"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

const (
	// viewsFolder is where a plugin keeps its view files.
	viewsFolder = "views"
	// maxViewsFolder is the most entries of that folder that are looked at.
	maxViewsFolder = 1000
)

// checkViews warns of what keeps a view file from being read, which the archive's own rules do not say: a file under
// views/ that the manifest does not name, and no min_ide_version on a plugin that declares views.
func (c *checker) checkViews() {
	var named []string
	if c.meta.Views != nil {
		named = c.meta.Views.Files
	}
	seen := 0
	// A folder that cannot be walked has nothing that is known to be left out.
	_ = fs.WalkDir(os.DirFS(c.dir), viewsFolder, func(name string, entry fs.DirEntry, err error) error {
		if seen++; err != nil || seen > maxViewsFolder {
			return fs.SkipAll
		}
		ext := path.Ext(name)
		if !entry.IsDir() && (ext == ".yaml" || ext == ".yml") && path.Base(name)[0] != '.' &&
			!slices.Contains(named, name) {
			c.report(StageManifest, RuleViewUnnamed, contract.SeverityWarning, name, 0,
				"plugin.yaml does not name this file under views/, so it is no view of the plugin.")
		}
		return nil
	})
	for file, read := range c.viewsRead() {
		if issue, foreign := view.Foreign(c.meta.ID, read); foreign {
			found := finding(StageManifest, RuleViewProvider, contract.SeverityWarning, file, 0, issue.Message)
			found.Path, found.Hint = issue.Path, issue.Hint
			c.add(found)
		}
	}
	if slices.Contains(c.meta.Capabilities, string(capability.Views)) && c.meta.MinIDEVersion == "" {
		c.report(StageManifest, RuleViewMinimum, contract.SeverityWarning, manifestName,
			lineOf(c.manifest, "capabilities"),
			"Omniview 0.36 installs this plugin and shows nothing of its views, and a later app without views "+
				"refuses it. The manifest names no oldest app.")
	}
}

// viewsRead gives what can be read of each view file that the manifest names, in the manifest's order.
func (c *checker) viewsRead() iter.Seq2[string, view.View] {
	return func(yield func(string, view.View) bool) {
		if c.meta.Views == nil {
			return
		}
		for _, file := range c.meta.Views.Files {
			data, err := c.read(file, view.MaxFileBytes)
			if err != nil {
				continue
			}
			if read, _ := view.Decode(data); !yield(file, read) {
				return
			}
		}
	}
}

// viewNames takes the type that each view file is of: a view of the plugin's own type that is one letter from a type
// that is written elsewhere is warned of.
func (c *checker) viewNames(written *names) {
	for file, read := range c.viewsRead() {
		if read.Type != "" {
			written.selected(cmp.Or(read.Provider, c.meta.ID), read.Type, false, origin{file: file})
		}
	}
}
