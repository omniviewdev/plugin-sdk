package plugincheck

import (
	"bytes"
	"io/fs"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/templates"
)

// maxReadme is the largest README that the marketplace shows.
const maxReadme = 256 << 10

// githubRepository is the one form of a repository that the marketplace keeps.
var githubRepository = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}(\.git)?$`)

// templateDescriptions are the descriptions that ov plugin new writes and that an author is to replace.
func templateDescriptions() []string {
	var out []string
	for _, template := range []struct {
		files fs.FS
		name  string
	}{{templates.UI, "ui/plugin.yaml"}, {templates.Resource, "resource/plugin.yaml"}} {
		var meta config.PluginMeta
		data, err := fs.ReadFile(template.files, template.name)
		if err == nil && meta.Load(bytes.NewReader(data)) == nil && meta.Description != "" {
			out = append(out, meta.Description)
		}
	}
	return out
}

// checkPublish says what would keep the plugin from being published, or from being shown well: warnings, and errors
// with Publish.
func (c *checker) checkPublish() outcome {
	if c.meta == nil {
		return notRun("plugin.yaml does not load")
	}
	severity := contract.SeverityWarning
	if c.opts.Publish {
		severity = contract.SeverityError
	}
	say := func(rule, file, message string) { c.report(StagePublish, rule, severity, file, 0, message) }
	meta := c.meta
	if err := meta.ValidatePublish(); err != nil {
		say(RuleMissing, manifestName, strings.TrimPrefix(err.Error(), "plugin.yaml: "))
	}
	if meta.Repository != "" && !githubRepository.MatchString(meta.Repository) {
		say(RuleRepository, manifestName, "The marketplace drops a repository that is not on https://github.com.")
	}
	readme, err := c.read("README.md", maxReadme)
	switch {
	case err != nil:
		say(RuleReadme, "README.md", "There is no README.md that the listing can show: "+reason(err))
		readme = nil
	case !utf8.Valid(readme) || bytes.IndexByte(readme, 0) >= 0 || len(bytes.TrimSpace(readme)) == 0:
		say(RuleReadme, "README.md", "The README is empty or not UTF-8 text, so the listing stays blank.")
	}
	if !c.exists("LICENSE") {
		say(RuleLicence, "LICENSE", "There is no LICENSE file.")
	}
	if meta.IconURL == "" {
		say(RuleIcon, manifestName, "There is no icon_url, so the listing has no picture.")
	}
	for _, placeholder := range templateDescriptions() {
		if meta.Description == placeholder {
			say(RulePlaceholder, manifestName, "The description is the text of the template.")
		}
		if bytes.Contains(readme, []byte(placeholder)) {
			say(RulePlaceholder, "README.md", "The text of the template is still in the README.")
		}
	}
	if meta.HasUICapabilities() && !meta.HasBackendCapabilities() {
		say(RuleNoBackend, manifestName, "A plugin of only UI cannot be published yet.")
	}
	return ran
}
