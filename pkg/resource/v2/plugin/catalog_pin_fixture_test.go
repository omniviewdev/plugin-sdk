package plugin

import (
	"context"
	"sync"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func acceptedCatalogContext(
	ctx context.Context,
	t *testing.T,
	p resourcev2.Provider,
	route resourcev2.AccessRoute,
) context.Context {
	t.Helper()
	catalog, err := p.Catalog(ctx, resourcev2.CatalogRequest{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	return resourcev2.WithCatalogRevision(ctx, catalog.Revision)
}

func acceptedWireContext(
	ctx context.Context,
	t *testing.T,
	p resourcev2.Provider,
	route resourcev2.AccessRoute,
) context.Context {
	t.Helper()
	ctx, err := outgoingSession(acceptedCatalogContext(ctx, t, p, route))
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// acceptedQualifiedCatalogContext records one route's actual catalog observation.
func acceptedQualifiedCatalogContext(
	ctx context.Context,
	t *testing.T,
	p resourcev2.Provider,
	provider string,
	route resourcev2.AccessRoute,
) context.Context {
	t.Helper()
	catalog, err := p.Catalog(ctx, resourcev2.CatalogRequest{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	return resourcev2.WithCatalogRevisionForRoute(ctx, provider, route, catalog.Revision)
}

type testCatalogBinding struct {
	once  sync.Once
	epoch string
	err   error
}

func (b *testCatalogBinding) bind(catalog resourcev2.Catalog) (resourcev2.Catalog, error) {
	b.once.Do(func() { b.epoch, b.err = resourcev2.NewCatalogBindingEpoch() })
	if b.err != nil {
		return resourcev2.Catalog{}, b.err
	}
	revision, err := resourcev2.BindCatalogRevision(b.epoch, catalog.Revision)
	if err != nil {
		return resourcev2.Catalog{}, err
	}
	catalog.Revision = revision
	return catalog, nil
}
