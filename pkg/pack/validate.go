package pack

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
	"github.com/omniviewdev/plugin-sdk/pkg/view"
	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

// manifest reads, loads and stamps plugin.yaml, and holds it as it is packed.
func (c *collector) manifest() (config.PluginMeta, error) {
	data, err := c.file(manifestName, maxManifestBytes)
	if err != nil {
		return config.PluginMeta{}, err
	}
	meta, err := loadManifest(data)
	if err != nil {
		return config.PluginMeta{}, err
	}
	stamped, err := stampManifest(data, c.src.Version, c.src.ID)
	if err != nil {
		return config.PluginMeta{}, err
	}
	c.sourceID = meta.ID
	if !slices.Equal(stamped, data) {
		if meta, err = loadManifest(stamped); err != nil {
			return config.PluginMeta{}, err
		}
	}
	c.add(manifestName, stamped)
	return meta, nil
}

func loadManifest(data []byte) (config.PluginMeta, error) {
	var meta config.PluginMeta
	if err := meta.Load(strings.NewReader(string(data))); err != nil {
		return config.PluginMeta{}, &InvalidError{
			Findings: contract.ManifestFindings([]contract.ManifestProblem{contract.ManifestProblemOf(err)}),
		}
	}
	return meta, nil
}

// moved is the ids of a stamp, and whether it changes the plugin's id.
func (c *collector) moved(meta *config.PluginMeta) (string, string, bool) {
	return c.sourceID, meta.ID, c.sourceID != meta.ID
}

func (c *collector) themes(meta *config.PluginMeta) error {
	if meta.Themes == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, name := range meta.Themes.Families {
		data, err := c.declared(name, theme.MaxFileSize)
		if err != nil {
			return err
		}
		family, err := theme.ParseFamily(meta.ID, data)
		if err != nil {
			return invalidData(name, brokenFamily)
		}
		if seen[family.ID] {
			return invalidData(name, brokenFamilyTwice)
		}
		seen[family.ID] = true
		c.add(name, data)
	}
	return nil
}

func (c *collector) checks(meta *config.PluginMeta) error {
	if meta.Checks == nil {
		return nil
	}
	names := meta.Checks.Packs
	from, to, moved := c.moved(meta)
	packs := make([]check.Pack, len(names))
	for i, name := range names {
		data, err := c.declared(name, check.MaxPackBytes)
		if err != nil {
			return err
		}
		// The source is decoded before it is stamped: a stamp encodes one document, whatever the file holds.
		if packs[i], err = check.DecodePack(data); err != nil {
			return invalidData(name, err)
		}
		if moved {
			if data, err = stampChecks(data, from, to); err != nil {
				return err
			}
			if packs[i], err = check.DecodePack(data); err != nil {
				return invalidData(name, err)
			}
		}
		c.add(name, data)
	}
	issues := check.Validate(meta.ID, packs...)
	if len(issues) == 0 {
		return c.named(packs)
	}
	findings := make([]contract.Finding, len(issues))
	for i, issue := range issues {
		findings[i] = contract.DataFileInvalid(names[packOf(issue, packs)], issue)
	}
	return &InvalidError{Findings: findings}
}

// named holds the files that valid check packs name: the docs of a check and the steps of a manual fix, which a host
// reads from the installed plugin. Every one that is not there is a finding.
func (c *collector) named(packs []check.Pack) error {
	var findings []contract.Finding
	seen := map[string]bool{"": true}
	var failed error
	take := func(name string) {
		if seen[name] || failed != nil {
			return
		}
		seen[name] = true
		data, err := c.file(name, check.MaxPackBytes)
		switch {
		case err == nil:
			c.add(name, data)
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, errTooLarge):
			findings = append(findings, contract.DataFileInvalid(name, brokenNamed))
		default:
			failed = err
		}
	}
	for i := range packs {
		for j := range packs[i].Checks {
			declared := &packs[i].Checks[j]
			take(declared.Docs)
			for k := range declared.Fixes {
				take(declared.Fixes[k].Steps)
			}
		}
	}
	if failed != nil || len(findings) == 0 {
		return failed
	}
	return &InvalidError{Findings: findings}
}

// views holds the view files that the manifest declares to their format, together: a plugin has one view of a type.
func (c *collector) views(meta *config.PluginMeta) error {
	if meta.Views == nil {
		return nil
	}
	files := make([]view.File, len(meta.Views.Files))
	for i, name := range meta.Views.Files {
		data, err := c.declared(name, view.MaxFileBytes)
		if err != nil {
			return err
		}
		files[i] = view.File{Name: name, Data: data}
		c.add(name, data)
	}
	results, issues := view.Check(meta.ID, files)
	if len(issues) == 0 {
		return nil
	}
	findings := make([]contract.Finding, 0, len(issues))
	listed := make(map[string]bool, len(files))
	for _, issue := range issues {
		listed[issue.File] = true
		// The line that counts the issues that were left out is of no one file, and names files in a sentence that may
		// be too long for a report to quote.
		if issue.More > 0 {
			issue = view.Issue{
				Message: "Problems of the view files that are not listed: " + strconv.Itoa(issue.More) + ".",
				Hint:    "Check the views with ov view check.",
			}
		}
		findings = append(findings, contract.DataFileInvalid(cmp.Or(issue.File, manifestName), issue))
	}
	// A bad file none of whose issues is listed is said by itself.
	for i := range results {
		if !results[i].OK && !listed[files[i].Name] {
			findings = append(findings, contract.DataFileInvalid(files[i].Name, view.Issue{
				Message: "This file has problems that are not listed.", Hint: "Check it alone with ov view check.",
			}))
		}
	}
	return &InvalidError{Findings: findings}
}

// packOf is the position of the pack that an issue is about: the one its check or field names, else the first.
func packOf(issue check.Issue, packs []check.Pack) int {
	for _, text := range []string{issue.Check, issue.Field} {
		if rest, found := strings.CutPrefix(text, "packs["); found {
			position, _, _ := strings.Cut(rest, "]")
			if i, err := strconv.Atoi(position); err == nil && i >= 0 && i < len(packs) {
				return i
			}
		}
	}
	for i := range packs {
		for _, declared := range packs[i].Checks {
			if declared.ID == issue.Check {
				return i
			}
		}
	}
	return 0
}

// visuals validates the visual packs as a host does, and holds every file that the validation read.
func (c *collector) visuals(meta *config.PluginMeta) error {
	from, to, moved := c.moved(meta)
	var last string
	var failed error
	_, err := visuals.ValidateDeclared(*meta, func(name string, limit int) ([]byte, error) {
		last = name
		data, err := c.file(name, limit)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errTooLarge) {
				failed = err
			}
			return nil, err
		}
		if moved && meta.Visuals != nil && slices.Contains(meta.Visuals.Packs, name) {
			data = stampVisualPack(data, from, to)
		}
		c.add(name, data)
		return data, nil
	})
	if failed != nil {
		return failed
	}
	if err == nil {
		return nil
	}
	if last == "" {
		last = manifestName
	}
	return invalidData(last, brokenVisuals)
}

// agent loads the agent pack twice: from the folder, whose loader also refuses links and special files, and from the
// bytes that are packed.
func (c *collector) agent(meta *config.PluginMeta) error {
	if meta.Agent == nil {
		return nil
	}
	if _, findings := agent.LoadDir(c.src.Dir, *meta.Agent, meta.ID); agent.HasErrors(findings) {
		return agentRefusal(findings)
	}
	files := fstest.MapFS{}
	root, err := os.OpenRoot(c.src.Dir)
	if err != nil {
		return err
	}
	walkErr := fs.WalkDir(root.FS(), "agent", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := c.file(name, maxDataBytes)
		if err != nil {
			return err
		}
		files[name] = &fstest.MapFile{Data: data, Mode: fileMode}
		c.add(name, data)
		return nil
	})
	if err = errors.Join(walkErr, root.Close()); err != nil {
		return err
	}
	if _, findings := agent.Load(files, *meta.Agent, meta.ID); agent.HasErrors(findings) {
		return agentRefusal(findings)
	}
	return nil
}

func agentRefusal(found []agent.Finding) error {
	var findings []contract.Finding
	for _, finding := range found {
		if finding.Severity == agent.SeverityError {
			findings = append(findings, contract.DataFileInvalid(finding.File, finding))
		}
	}
	return &InvalidError{Findings: findings}
}

// validateText refuses a README or licence of a theme bundle that a host would refuse.
func validateText(name string, data []byte) error {
	if err := theme.ValidateArchiveText(data); err != nil {
		return invalidData(name, brokenText)
	}
	return nil
}
