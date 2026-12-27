package view

// FirstRelease is the first release of Omniview that reads view files: what a plugin with views writes as
// min_ide_version.
const FirstRelease = "0.37.0"

// Foreign is the warning of a view whose provider is another plugin than plugin, the id of the plugin whose file it is,
// or empty where that is not known. Omniview draws a view only of a plugin's own types, so such a file is read, refused
// by the app and drawn nowhere. It is false for a view of the plugin's own types.
func Foreign(plugin string, view View) (Issue, bool) {
	if view.Provider == "" || view.Provider == plugin {
		return Issue{}, false
	}
	issue := Issue{
		Path:    "/provider",
		Message: "Omniview draws no view of another plugin's type yet, and provider names another plugin.",
		Hint: "Omniview does not draw this file: remove provider for a type of your own plugin, or wait for a " +
			"release that draws it.",
	}
	if plugin == "" {
		issue.Message = "Omniview draws a view only of a plugin's own types, and provider names a plugin."
		issue.Hint = "Remove provider for a type of your own plugin: no plugin.yaml that can be read says it is this one."
	}
	return issue, true
}
