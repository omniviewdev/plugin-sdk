package resourcev2

import (
	"slices"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

const (
	// maxShortNames is the most short names a type declares. It is the limit of a keyword list.
	maxShortNames = sdkaction.MaxKeywords
	// maxShortNameBytes is the longest short name.
	maxShortNameBytes = 16
)

// validateSearchMetadata admits the words a search reads on a resource type: its description, short names, categories
// and keywords. The description has the limits of an action's, and categories and keywords are keywords of an action
// (sdkaction.ValidateKeywords). A short name is 1 to 16 lowercase ASCII letters or digits, as kubectl writes one.
func validateSearchMetadata(t *ResourceType) error {
	if err := sdkaction.ValidateDescription(t.Description); err != nil {
		return invalid(err.Error())
	}
	if len(t.ShortNames) > maxShortNames {
		return invalid("at most 8 short names are allowed")
	}
	for i, name := range t.ShortNames {
		if !validShortName(name) {
			return invalid("short name must be 1 to 16 lowercase letters or digits")
		}
		if slices.Contains(t.ShortNames[:i], name) {
			return invalid("duplicate short name")
		}
	}
	if err := sdkaction.ValidateKeywords(t.Categories); err != nil {
		return invalid("categories: " + err.Error())
	}
	if err := sdkaction.ValidateKeywords(t.Keywords); err != nil {
		return invalid("keywords: " + err.Error())
	}
	return nil
}

// copyStringList copies a list that is absent when it is empty, on the wire and in a decoded catalog.
func copyStringList(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return copyStrings(s)
}

func validShortName(s string) bool {
	if len(s) < 1 || len(s) > maxShortNameBytes {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
