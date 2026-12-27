package plugincheck_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

func viewsFiles() map[string]string {
	view := "format: omniview.view/v1\nkind: detail\ntype: k8s:karpenter.sh/nodepools\n" +
		"sections:\n  - {id: fields, kind: fields}\n"
	return map[string]string{
		"plugin.yaml": "id: acme-views\nversion: 0.1.0\nname: Views\ndescription: Views.\ncapabilities: [views]\n" +
			"views: {files: [views/pool.yaml]}\n",
		"views/pool.yaml": view,
	}
}

func viewFindings(report plugincheck.Report) []string {
	out := []string{}
	for _, f := range report.Findings {
		if strings.HasPrefix(f.Rule, "views.") || f.Rule == "K010" || f.Rule == plugincheck.RuleTypesNear {
			out = append(out, string(f.Severity)+" "+f.Rule+" "+f.File+" "+f.Path)
		}
	}
	return out
}

func TestCheckWarnsOfWhatKeepsAViewFromBeingRead(t *testing.T) {
	plugin := viewsFiles()
	plugin["views/left.yaml"] = plugin["views/pool.yaml"]
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	assert.ElementsMatch(t, []string{"warning views.min-version plugin.yaml ", "warning views.unnamed views/left.yaml "},
		viewFindings(report))

	plugin = viewsFiles()
	plugin["plugin.yaml"] += "min_ide_version: 0.40.0\n"
	report = check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	assert.Empty(t, viewFindings(report))
}

func TestCheckSaysABadViewWithItsPlaceAndFix(t *testing.T) {
	plugin := viewsFiles()
	plugin["plugin.yaml"] += "min_ide_version: 0.40.0\n"
	plugin["views/pool.yaml"] += "  - {id: more, kind: facts, title: a b c d, rows: [{id: a, label: A, value: /a}]}\n"
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Equal(t, []string{"error K010 views/pool.yaml /sections/1/title"}, viewFindings(report))
	for _, f := range report.Findings {
		if f.Rule == "K010" {
			assert.Equal(t, 6, f.Line)
			assert.Equal(t, "Shorten the title.", f.Hint)
		}
	}
}

// A type one letter from a type that is written elsewhere is warned of, as every name of a data file is.
func TestCheckReadsTheTypeOfAViewAmongTheNames(t *testing.T) {
	plugin := viewsFiles()
	plugin["plugin.yaml"] = "id: acme-views\nversion: 0.1.0\nname: Views\ndescription: Views.\n" +
		"capabilities: [views, ui]\nmin_ide_version: 0.40.0\nviews: {files: [views/pool.yaml, views/claim.yaml]}\n"
	plugin["views/claim.yaml"] = strings.Replace(plugin["views/pool.yaml"], "nodepools", "nodepool", 1)
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	assert.Contains(t, viewFindings(report)[0], plugincheck.RuleTypesNear)
}

// A problem of a whole file has no place in it and still says its fix.
func TestCheckSaysTheFixOfAWholeViewFile(t *testing.T) {
	plugin := viewsFiles()
	plugin["views/pool.yaml"] = "# nothing but a comment\n"
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	hints := []string{}
	for _, f := range report.Findings {
		if f.Rule == "K010" {
			hints = append(hints, f.Hint)
		}
	}
	require.NotEmpty(t, hints)
	assert.True(t, strings.HasPrefix(hints[0], "A view file starts with format:"), hints[0])
}

// The app draws a view only of a plugin's own types, which nothing but this warning says of a file of another's.
func TestCheckWarnsOfAViewOfAnotherPluginsType(t *testing.T) {
	plugin := viewsFiles()
	plugin["plugin.yaml"] += "min_ide_version: 0.37.0\n"
	plugin["views/pool.yaml"] = "provider: acme-views\n" + plugin["views/pool.yaml"]
	dir := write(t, plugin)
	assert.Empty(t, viewFindings(check(t, plugincheck.Options{Dir: dir, Quick: true})), "a type of its own")

	plugin["views/pool.yaml"] = strings.Replace(plugin["views/pool.yaml"], "acme-views", "kubernetes", 1)
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	assert.Equal(t, []string{"warning views.provider views/pool.yaml /provider"}, viewFindings(report))
}
