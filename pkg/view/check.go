package view

import (
	"strconv"
	"strings"
)

// File is one view file of a plugin.
type File struct {
	// Name is how the issues name the file.
	Name string
	Data []byte
}

// Result is what Check says of one file.
type Result struct {
	// View is what was read of the file, without the sections that are left out where it is Drawn. It is empty for a
	// file that was not read.
	View View
	// OK says that the file has no issue, also none that the list of issues left out.
	OK bool
	// Drawn says that an app draws View: the file is OK, or each of its issues is LeftOut.
	Drawn bool
}

// Check reads the view files of one plugin and says every problem of them, offline: those of each file, as Decode has
// them, and the limits of a plugin's files together, of which the most important is one view of a type. It returns a
// result for each file, in the order of the files, and the issues, at most MaxIssues and one that counts the rest. A
// file past the limit of the files or of their bytes together is named and not read.
//
// plugin is the id of the plugin, or empty where it is not known. A view whose provider is that id is of the plugin's
// own type, as one with no provider is, so that the two are not taken for views of two types.
func Check(plugin string, files []File) ([]Result, []Issue) {
	var found issues
	results := make([]Result, len(files))
	// first is the file that has the view of each type.
	first := make(map[[2]string]string, len(files))
	total := 0
	for i, file := range files {
		before, leftOut := found.count(), found.leftOut
		total += len(file.Data)
		switch {
		case i >= MaxViews:
			found.add(Issue{
				File: file.Name, Message: "A plugin has at most " + strconv.Itoa(MaxViews) +
					" view files: this one is not read.",
				Hint: "Remove views that the plugin can do without.",
			})
		case total > MaxSetBytes:
			found.add(Issue{
				File: file.Name, Message: "The view files of a plugin are at most " + strconv.Itoa(MaxSetBytes/kibi) +
					" KiB together: this one is not read.",
				Hint: "Make them smaller.",
			})
		default:
			view, typeLine := decode(file.Name, file.Data, &found)
			results[i].View = view
			checkOneOfAType(plugin, file.Name, view, typeLine, first, &found)
		}
		results[i].OK = found.count() == before
		results[i].Drawn = found.count()-before == found.leftOut-leftOut
	}
	return results, nameUnlisted(found.list(), files, results)
}

// checkOneOfAType refuses a second view of a type. first holds the file of the view of each type.
func checkOneOfAType(plugin, file string, view View, typeLine int, first map[[2]string]string, found *issues) {
	if view.Type == "" {
		return
	}
	provider := view.Provider
	if provider == plugin {
		provider = ""
	}
	key := [2]string{provider, view.Type}
	if other, taken := first[key]; taken {
		found.add(Issue{
			File: file, Line: typeLine, Path: pointerType,
			Message: "A plugin has one view of a type, and another file has the view of this one.",
			Hint:    "Join the sections into " + other + " and remove this file.",
		})
		return
	}
	first[key] = file
}

// nameUnlisted names, in the line that counts the issues that were left out, the files whose issues are all among
// them, so that no file passes for good.
func nameUnlisted(list []Issue, files []File, results []Result) []Issue {
	if len(list) == 0 || list[len(list)-1].More == 0 {
		return list
	}
	listed := make(map[string]bool, len(list))
	for _, issue := range list {
		listed[issue.File] = true
	}
	var unlisted []string
	for i, file := range files {
		if !results[i].OK && !listed[file.Name] {
			unlisted = append(unlisted, file.Name)
		}
	}
	if len(unlisted) > 0 {
		last := &list[len(list)-1]
		last.Message += ", among them every problem of " + strings.Join(unlisted, ", ")
		last.Hint = "Check those files alone."
	}
	return list
}

// Catalog says what types there are.
type Catalog interface {
	// Representations gives the ids of the representations of a type of a provider, and false when there is no such
	// type. An empty provider is the plugin whose view it is.
	Representations(provider, resourceType string) ([]string, bool)
}

// Resolve says whether the type of a view is in the catalog, and whether it has a representation that the view fits.
// A type that a catalog lacks may be in it later: an issue of Resolve is no fault of the file.
func Resolve(view View, catalog Catalog) []Issue {
	served, ok := catalog.Representations(view.Provider, view.Type)
	if !ok {
		return []Issue{{
			Path: "/type", Message: "The catalog has no such type.",
			Hint: "Write the id of a type that the provider serves, and its provider.",
		}}
	}
	if len(view.Representations) == 0 {
		return nil
	}
	for _, wanted := range view.Representations {
		for _, have := range served {
			if wanted == have {
				return nil
			}
		}
	}
	return []Issue{{
		Path: "/representations", Message: "The type has none of these representations.",
		Hint: "Name a version that the provider serves, or remove representations.",
	}}
}
