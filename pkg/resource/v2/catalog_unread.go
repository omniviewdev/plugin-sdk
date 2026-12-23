package resourcev2

import (
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// maxUnreadBytes is the longest selector of Catalog.Unread, as long as the longest type a check or a visual names.
const maxUnreadBytes = 256

// validUnreadSelector reports whether one entry of Catalog.Unread is a selector a host takes.
func validUnreadSelector(selector string) bool {
	return len(selector) <= maxUnreadBytes && plainPresentationText(selector) && typeselect.Valid(selector)
}

// validUnread reports whether a list keeps the rules of Catalog.Unread.
func validUnread(unread []string) bool {
	if len(unread) > MaxCatalogUnread {
		return false
	}
	for i, selector := range unread {
		if !validUnreadSelector(selector) || i > 0 && unread[i-1] >= selector {
			return false
		}
	}
	return true
}

// repairUnread makes a list that keeps the rules say what the given one says, so that a slip of its author does not
// cost a person the catalog: it is sorted and its repeats are dropped, and a list that still cannot be told, for an
// entry that is no selector or for more than MaxCatalogUnread of them, is every type. The result owns its storage.
func repairUnread(unread []string) []string {
	if len(unread) == 0 {
		return nil
	}
	if slices.ContainsFunc(unread, func(selector string) bool { return !validUnreadSelector(selector) }) {
		return []string{"*"}
	}
	repaired := slices.Compact(slices.Sorted(slices.Values(unread)))
	if len(repaired) > MaxCatalogUnread {
		return []string{"*"}
	}
	return repaired
}

// unread decodes Catalog.Unread. A list that breaks a rule is read as every type, and counted: a host cannot tell what
// such a provider did not read. The result owns its storage.
func (d *adapterDecoder) unread(p []string) ([]string, int) {
	switch {
	case len(p) == 0:
		return nil, 0
	case !validUnread(p):
		return []string{"*"}, 1
	}
	return slices.Clone(p), 0
}
