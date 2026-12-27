package view

import "strconv"

// File is one view file of a plugin.
type File struct {
	// Name is how the issues name the file.
	Name string
	Data []byte
}

// Check reads the view files of one plugin and says every problem of them, offline: those of each file, as Decode has
// them, and the limits of a plugin's files together, of which the most important is one view of a type. It returns the
// views in the order of the files, and the issues, at most MaxIssues and one that counts the rest. A view of a file
// with an issue is not drawn.
func Check(files []File) ([]View, []Issue) {
	var found issues
	if len(files) > MaxViews {
		found.add(Issue{
			Message: "A plugin has at most " + strconv.Itoa(MaxViews) + " view files.",
			Hint:    "Remove views that the plugin can do without.",
		})
	}
	total := 0
	for _, file := range files {
		total += len(file.Data)
	}
	if total > MaxSetBytes {
		found.add(Issue{
			Message: "The view files of a plugin are at most " + strconv.Itoa(MaxSetBytes/kibi) + " KiB together.",
			Hint:    "Make them smaller.",
		})
	}
	views := make([]View, len(files))
	// first is the file that has the view of each type.
	first := make(map[[2]string]string, len(files))
	for i, file := range files {
		view, typeLine := decode(file.Name, file.Data, &found)
		views[i] = view
		if view.Type == "" {
			continue
		}
		key := [2]string{view.Provider, view.Type}
		if other, taken := first[key]; taken {
			found.add(Issue{
				File: file.Name, Line: typeLine, Path: "/type",
				Message: "A plugin has one view of a type, and another file has the view of this one.",
				Hint:    "Join the sections into " + other + " and remove this file.",
			})
			continue
		}
		first[key] = file.Name
	}
	return views, found.list()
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
