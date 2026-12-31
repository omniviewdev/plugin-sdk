package plugin //nolint:testpackage // The test calls the unexported admission of a prepared action.

import (
	"context"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// ownKeyProvider serves a type that is held by a key of a kind that its catalog adds.
type ownKeyProvider struct{ preparedActionProvider }

func (p *ownKeyProvider) Catalog(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	catalog, err := p.preparedActionProvider.Catalog(ctx, in)
	kind := catalog.Provider + ".serial"
	catalog.KeyKinds = []link.KindSpec{
		{Name: kind, Form: link.FormExact, Cardinality: link.Exclusive, Strength: link.Strong},
	}
	catalog.Types[0].Keys = []link.KeyField{{Kind: kind, Path: "serial"}}
	return catalog, err
}

// The client checks a prepared action against its type alone, which does not say the kinds that the catalog adds.
func TestPreparedActionRunsOnATypeWithAKeyKindOfItsOwn(t *testing.T) {
	descriptor := preparedDescriptor(sdkaction.ScopeInstance, false)
	var rpcs preparedRPCs
	server := rpcs.server()
	RegisterServer(server, &ownKeyProvider{preparedActionProvider{descriptor: descriptor}})
	client := NewClient(pipe(t, server))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), client, descriptor)
	if len(typ.Keys) != 1 {
		t.Fatalf("the type has no key: %+v", typ)
	}
	if got := runPreparedAction(ctx, client, in, typ, false); got.err != nil {
		t.Fatalf("the action was refused: %v", got.err)
	}
}
