package resourcev2

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The controller binds what was not read into the revision, so a provider that does not change its own revision when a
// group goes unread is still read again.
func TestTheControllersRevisionCoversWhatWasNotRead(t *testing.T) {
	var unread []string
	cfg := controllerConfig()
	declared := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, request CatalogRequest) (Catalog, error) {
		catalog, err := declared(ctx, request)
		catalog.Unread = unread
		return catalog, err
	}
	c := newTestController(t, cfg)
	revision := func(of ...string) string {
		unread = of
		catalog, err := c.Catalog(t.Context(), CatalogRequest{Route: AccessRoute{Connection: "explicit"}})
		require.NoError(t, err)
		return catalog.Revision
	}
	native, err := declared(t.Context(), CatalogRequest{Route: AccessRoute{Connection: "explicit"}})
	require.NoError(t, err)

	whole := revision()
	assert.Equal(t, boundCatalogRevision(c.catalogNonce, native.Revision), whole, "nothing unread changes nothing")
	one := revision("a/*")
	assert.NotEqual(t, whole, one)
	assert.NotEqual(t, one, revision("b/*"))
	assert.Equal(t, revision("a/*", "b/*"), revision("b/*", "a/*", "a/*"), "the order it is written in says nothing")
}
