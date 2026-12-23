package resourcev2

import (
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// maxUnreadBytes is the longest selector of Catalog.Unread, as long as the longest type a check or a visual names.
const maxUnreadBytes = 256

// validUnread reports whether a list keeps the rules of Catalog.Unread.
func validUnread(unread []string) bool {
	if len(unread) > MaxCatalogUnread {
		return false
	}
	for i, selector := range unread {
		if len(selector) > maxUnreadBytes || !plainPresentationText(selector) || !typeselect.Valid(selector) ||
			i > 0 && unread[i-1] >= selector {
			return false
		}
	}
	return true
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
