package resourcev2_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func unreadCatalog(unread ...string) resourcev2.Catalog {
	return resourcev2.Catalog{
		Provider: "acme", Revision: "unread-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{}, Unread: unread,
	}
}

func selectors(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("acme:g%03d/*", i)
	}
	return out
}

func TestUnreadCrossesTheWire(t *testing.T) {
	for name, unread := range map[string][]string{
		"none":            nil,
		"one group":       {"acme:widgets.example/*"},
		"the most of one": selectors(resourcev2.MaxCatalogUnread),
		"everything":      {"*"},
		"the longest":     {strings.Repeat("a", 256)},
	} {
		catalog := unreadCatalog(unread...)
		require.NoError(t, resourcev2.ValidateAuthoredCatalog(catalog), name)
		wire, err := resourcev2.ToProtoCatalog(catalog)
		require.NoError(t, err, name)
		got, err := resourcev2.FromProtoCatalog(wire)
		require.NoError(t, err, name)
		assert.Equal(t, unread, got.Unread, name)
		assert.Zero(t, got.Dropped.Unread, name)
	}
}

// A list that breaks a rule is the author's error. A host never refuses a catalog for it: it cannot tell what was not
// read, so it reads that everything may be, and counts it.
func TestABadUnreadListIsRefusedToItsAuthorAndReadAsEverything(t *testing.T) {
	for name, unread := range map[string][]string{
		"too many":             selectors(resourcev2.MaxCatalogUnread + 1),
		"not sorted":           {"b/*", "a/*"},
		"twice":                {"a/*", "a/*"},
		"not a selector":       {"a*"},
		"empty":                {""},
		"a control character":  {"a\n/*"},
		"a format character":   {"a\u202e/*"},
		"longer than any type": {strings.Repeat("a", 257)},
	} {
		catalog := unreadCatalog(unread...)
		err := resourcev2.ValidateAuthoredCatalog(catalog)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "\u202e", name)
		require.NoError(t, resourcev2.ValidateCatalog(catalog), "%s: a host admits it", name)

		wire, err := resourcev2.ToProtoCatalog(catalog)
		require.NoError(t, err, name)
		got, err := resourcev2.FromProtoCatalog(wire)
		require.NoError(t, err, name)
		assert.Equal(t, []string{"*"}, got.Unread, name)
		assert.Equal(t, 1, got.Dropped.Unread, name)
	}
}
