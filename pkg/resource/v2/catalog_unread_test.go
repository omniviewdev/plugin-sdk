package resourcev2_test

import (
	"encoding/json"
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

// A list that breaks a rule is found by the author's tests. A live catalog is never refused for it: the SDK repairs it
// as it sends it, and a host that is sent one as it is cannot tell what was not read, so it reads that everything may
// be, and counts it.
// repairs are the lists as an author may write them and as they are sent and read.
func repairs() map[string]struct{ written, sent []string } {
	return map[string]struct{ written, sent []string }{
		"not sorted":     {[]string{"b/*", "a/*"}, []string{"a/*", "b/*"}},
		"twice":          {[]string{"a/*", "a/*"}, []string{"a/*"}},
		"not a selector": {[]string{"a/*", "a*"}, []string{"*"}},
		"too many":       {selectors(resourcev2.MaxCatalogUnread + 1), []string{"*"}},
		"the most, one twice": {
			append(selectors(resourcev2.MaxCatalogUnread), "acme:g000/*"), selectors(resourcev2.MaxCatalogUnread),
		},
	}
}

func TestAListIsRepairedAsItIsSentAndReadFromJSON(t *testing.T) {
	for name, tc := range repairs() {
		wire, err := resourcev2.ToProtoCatalog(unreadCatalog(tc.written...))
		require.NoError(t, err, name)
		assert.Equal(t, tc.sent, wire.GetUnread(), name)

		data, err := json.Marshal(unreadCatalog(tc.written...))
		require.NoError(t, err, name)
		var read resourcev2.Catalog
		require.NoError(t, json.Unmarshal(data, &read), name)
		assert.Equal(t, tc.sent, read.Unread, name)
	}
}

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
		require.NoError(t, resourcev2.ValidateAuthoredCatalogFeatures(catalog, resourcev2.FeatureSet{}),
			"%s: a live catalog is not refused", name)

		wire, err := resourcev2.ToProtoCatalog(unreadCatalog())
		require.NoError(t, err, name)
		wire.Unread = unread
		got, err := resourcev2.FromProtoCatalog(wire)
		require.NoError(t, err, name)
		assert.Equal(t, []string{"*"}, got.Unread, name)
		assert.Equal(t, 1, got.Dropped.Unread, name)
	}
}
