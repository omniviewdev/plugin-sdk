package pack_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

const viewsManifest = `id: acme-views
version: 0.1.0
name: Widget views
description: The Overview of a widget.
capabilities: [views]
min_ide_version: 0.40.0
views: {files: [views/widget.yaml]}
`

const widgetView = `format: omniview.view/v1
kind: detail
type: acme::v1::Widget
sections:
  - id: state
    kind: facts
    title: State
    rows:
      - {id: name, label: Name, value: /metadata/name}
`

// viewsPlugin is the folder of a plugin of one manifest and one view.
func viewsPlugin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "plugin.yaml", viewsManifest)
	put(t, dir, "views/widget.yaml", widgetView)
	return dir
}

func TestAPluginOfOneViewPacksVerifiesAndIsDataOnly(t *testing.T) {
	dir := viewsPlugin(t)
	result, err := pack.Build(t.Context(), pack.Options{Dir: dir, Out: filepath.Join(dir, "dist")})
	require.NoError(t, err)
	names, members := read(t, result.Written[0])
	assert.Contains(t, names, "views/widget.yaml")
	assert.Equal(t, widgetView, members["views/widget.yaml"].content)

	collected, err := pack.Collect(pack.Source{Dir: dir})
	require.NoError(t, err)
	assert.True(t, collected.Manifest.IsDataOnly())

	report, err := pack.Verify(t.Context(), pack.VerifyOptions{Archive: result.Written[0]})
	require.NoError(t, err)
	for _, finding := range report.Findings {
		assert.NotEqual(t, contract.SeverityError, finding.Severity, finding.Message)
	}
}

// refusals are the findings of a source that is refused.
func refusals(t *testing.T, dir string) []contract.Finding {
	t.Helper()
	err := pack.CheckData(dir)
	var invalid *pack.InvalidError
	require.ErrorAs(t, err, &invalid)
	_, built := pack.Build(t.Context(), pack.Options{Dir: dir, Out: filepath.Join(dir, "dist")})
	require.ErrorAs(t, built, &invalid)
	return invalid.Findings
}

func TestABadViewIsK010WithItsPlace(t *testing.T) {
	dir := viewsPlugin(t)
	put(t, dir, "views/widget.yaml", widgetView+"      - {id: age, label: a b c d, value: /a}\n")
	findings := refusals(t, dir)
	require.Len(t, findings, 1)
	assert.Equal(t, contract.Finding{
		Stage: findings[0].Stage, Rule: "K010", Severity: contract.SeverityError, File: "views/widget.yaml", Line: 10,
		Path:    "/sections/0/rows/1/label",
		Message: "views/widget.yaml: /sections/0/rows/1/label: A label is at most 3 words.",
		Hint:    "Shorten the label.",
	}, findings[0])
}

// Each sentence of a view is one that a report can quote: none is replaced by the sentence for any data file.
func TestEveryProblemOfTheCorpusIsSaidByAReport(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "view", "testdata", "bad", "*.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		data, readErr := os.ReadFile(file)
		require.NoError(t, readErr)
		_, issues := view.Decode(data)
		for _, issue := range issues {
			finding := contract.DataFileInvalid("views/a.yaml", issue)
			assert.Contains(t, finding.Message, issue.Message, "%s: %s", file, issue.Path)
			assert.Equal(t, issue.Path, finding.Path, file)
			assert.Equal(t, issue.Hint, finding.Hint, file)
		}
	}
}

// A view of the plugin's own type is one whether it names the plugin as provider or no provider.
func TestAPluginHasOneViewOfItsOwnType(t *testing.T) {
	dir := viewsPlugin(t)
	put(t, dir, "plugin.yaml", "id: acme-views\nversion: 0.1.0\ncapabilities: [views]\n"+
		"views: {files: [views/widget.yaml, views/again.yaml]}\n")
	put(t, dir, "views/again.yaml", "provider: acme-views\n"+widgetView)
	findings := refusals(t, dir)
	require.Len(t, findings, 1)
	assert.Equal(t, "views/again.yaml", findings[0].File)
	assert.Equal(t, "/type", findings[0].Path)
}

func TestAViewFileIsAPlainFileOfTheSource(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string){
		"not there": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(dir, "views", "widget.yaml")))
		},
		"a link": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(dir, "views", "widget.yaml"), filepath.Join(dir, "views", "real.yaml")))
			require.NoError(t, os.Symlink("real.yaml", filepath.Join(dir, "views", "widget.yaml")))
		},
		"another case of the name": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Rename(filepath.Join(dir, "views", "widget.yaml"), filepath.Join(dir, "views", "Widget.yaml")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := viewsPlugin(t)
			change(t, dir)
			require.Error(t, pack.CheckData(dir))
			_, err := pack.Collect(pack.Source{Dir: dir})
			require.Error(t, err)
		})
	}
}

// Past the issues that are listed, every bad file is still named, and the manifest is blamed for none of them.
func TestEveryBadViewFileIsNamed(t *testing.T) {
	dir := viewsPlugin(t)
	put(t, dir, "plugin.yaml", "id: acme-views\nversion: 0.1.0\ncapabilities: [views]\n"+
		"views: {files: [views/widget.yaml, views/other.yaml]}\n")
	rows := strings.Repeat("      - {id: a}\n", 30)
	put(t, dir, "views/widget.yaml", widgetView+rows)
	put(t, dir, "views/other.yaml", strings.Replace(widgetView, "Widget", "Other", 1)+"      - {id: b}\n")

	said := map[string][]contract.Finding{}
	for _, finding := range refusals(t, dir) {
		said[finding.File] = append(said[finding.File], finding)
	}
	require.Len(t, said["views/other.yaml"], 1)
	assert.Equal(t, "views/other.yaml: This file has problems that are not listed.",
		said["views/other.yaml"][0].Message)
	require.Len(t, said["plugin.yaml"], 1)
	assert.Regexp(t, `^plugin.yaml: Problems of the view files that are not listed: \d+\.$`,
		said["plugin.yaml"][0].Message)
}
