package resourcev2

import (
	"slices"

	"google.golang.org/protobuf/reflect/protoreflect"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

const (
	// maxShortNames is the most short names a type declares. It is the limit of a keyword list.
	maxShortNames = sdkaction.MaxKeywords
	// maxShortNameBytes is the longest short name.
	maxShortNameBytes = 16
)

// MaxShortNameBytes is the longest short name of a resource type.
const MaxShortNameBytes = maxShortNameBytes

// The JSON member names of the search metadata of a resource type. The protobuf field of the short names is
// short_names.
const (
	jsonShortNames = "shortNames"
	jsonCategories = "categories"
	jsonKeywords   = "keywords"
)

// searchWordList names a repeated field of ResourceType that holds search words, by its protobuf and JSON names, with
// the most entries it holds and the most bytes of an entry.
type searchWordList struct {
	proto, json    string
	items, itemLen int
}

// searchWordLists are the lists of search words of a resource type.
func searchWordLists() [3]searchWordList {
	return [3]searchWordList{
		{"short_names", jsonShortNames, maxShortNames, maxShortNameBytes},
		{jsonCategories, jsonCategories, sdkaction.MaxKeywords, sdkaction.MaxKeywordBytes},
		{jsonKeywords, jsonKeywords, sdkaction.MaxKeywords, sdkaction.MaxKeywordBytes},
	}
}

// searchWordListByJSON finds the list that a JSON member of that name holds.
func searchWordListByJSON(name string) (searchWordList, bool) {
	for _, list := range searchWordLists() {
		if list.json == name {
			return list, true
		}
	}
	return searchWordList{}, false
}

// searchWordListByProto finds the list that a repeated protobuf field holds, when the field is one of ResourceType's.
func searchWordListByProto(fd protoreflect.FieldDescriptor) (searchWordList, bool) {
	if fd.ContainingMessage().FullName() != "omniview.resource.v2.ResourceType" {
		return searchWordList{}, false
	}
	for _, list := range searchWordLists() {
		if protoreflect.Name(list.proto) == fd.Name() {
			return list, true
		}
	}
	return searchWordList{}, false
}

// checkSearchWords bounds a list of words in a protobuf before an adapter copies it.
func checkSearchWords(list searchWordList, words protoreflect.List) error {
	if words.Len() > list.items {
		return limited("search word list exceeds limit")
	}
	for i := range words.Len() {
		if len(words.Get(i).String()) > list.itemLen {
			return limited("search word exceeds limit")
		}
	}
	return nil
}

// validateSearchMetadata admits the short names, categories and keywords of a resource type, which are new: a host
// admits them by the same rules as an author. Categories and keywords are keywords of an action
// (sdkaction.ValidateKeywords). A short name is 1 to 16 lowercase ASCII letters or digits, as kubectl writes one.
func validateSearchMetadata(t *ResourceType) error {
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

// ValidateAuthoredCatalog admits a catalog as [ValidateCatalog] does and holds each type to the limits on its
// description that only an author meets (sdkaction.ValidateDescription): at most 1,024 characters, and a first sentence
// of at most 160.
//
// It holds each type's Presentation to every rule of [TypePresentation.Validate] too. A host that reads a block
// that breaks one does not refuse the catalog: it drops that type's block and counts it (Catalog.Dropped), so the
// rules are the author's to keep and the author is the one who sees the refusal. One rule is held here alone:
// StatusConditions need ConditionsField. A block without it is encoded and read, and its entries do nothing.
//
// A plugin runs it where it declares its catalog (ValidateProviderCatalog does), so the author sees a breach at
// build or test time. A host never does: the description is an existing member, so the catalog of a plugin built
// before the limits is admitted as it was under SDK v0.58.0. An installed plugin cannot be fixed by a later release
// of the host.
func ValidateAuthoredCatalog(c Catalog) error {
	if err := ValidateCatalog(c); err != nil {
		return err
	}
	if !validUnread(c.Unread) {
		return invalid("unread is at most 64 selectors of at most 256 plain bytes, sorted and none twice")
	}
	// An author's test is told of a plural that a host would drop. A live catalog is not refused for it, on either side.
	for i := range c.Types {
		if err := validatePlural(c.Types[i].Plural); err != nil {
			return err
		}
	}
	return validateAuthoredDescriptions(c)
}

// ValidateAuthoredCatalogFeatures is [ValidateCatalogFeatures] with the rules of [ValidateAuthoredCatalog], but for
// those of Catalog.Unread: it runs on every live catalog, and a list that breaks one is repaired instead.
func ValidateAuthoredCatalogFeatures(c Catalog, features FeatureSet) error {
	if err := ValidateCatalogFeatures(c, features); err != nil {
		return err
	}
	return validateAuthoredDescriptions(c)
}

func validateAuthoredDescriptions(c Catalog) error {
	for i := range c.Types {
		if err := sdkaction.ValidateDescription(c.Types[i].Description); err != nil {
			return invalid(err.Error())
		}
		if err := c.Types[i].Presentation.validateAuthored(); err != nil {
			return err
		}
	}
	return nil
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
